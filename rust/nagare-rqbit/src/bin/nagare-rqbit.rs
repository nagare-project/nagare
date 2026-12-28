use std::io::{BufRead, Read, Write};
use std::process::ExitCode;
use std::sync::Arc;

use anyhow::{Context, bail};
use nagare_rqbit::routes::build_router;
use nagare_rqbit::runtime::{NagareRuntime, StartupConfig};
use tokio::net::TcpListener;
use tokio::sync::oneshot;
use tracing::{info, warn};

const MAX_STARTUP_LINE_BYTES: usize = 64 * 1024;

#[tokio::main]
async fn main() -> ExitCode {
    let _ = tracing_subscriber::fmt()
        .with_writer(std::io::stderr)
        .with_target(false)
        .without_time()
        .try_init();

    match run().await {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            // Never log startup config JSON or tokens.
            let _ = writeln!(std::io::stderr(), "nagare-rqbit: {err:#}");
            ExitCode::FAILURE
        }
    }
}

async fn run() -> anyhow::Result<()> {
    let mut line = Vec::new();
    {
        let stdin = std::io::stdin();
        let reader = stdin.lock();
        let mut limited = reader.take((MAX_STARTUP_LINE_BYTES + 1) as u64);
        let read = limited
            .read_until(b'\n', &mut line)
            .context("read startup config from stdin")?;
        if read == 0 {
            bail!("stdin closed before startup config");
        }
        if line.len() > MAX_STARTUP_LINE_BYTES {
            bail!("startup config line exceeded maximum size");
        }
    }

    let config: StartupConfig = serde_json::from_slice(&line)
        .map_err(|_| anyhow::anyhow!("invalid startup config JSON"))?;
    let runtime = NagareRuntime::new(config).context("initialize runtime")?;

    let (stdin_eof_tx, stdin_eof_rx) = oneshot::channel::<()>();
    std::thread::spawn(move || {
        let mut stdin = std::io::stdin().lock();
        let mut buf = [0u8; 256];
        loop {
            match stdin.read(&mut buf) {
                Ok(0) => break,
                Err(err) if err.kind() == std::io::ErrorKind::Interrupted => continue,
                Err(_) => break,
                Ok(_) => continue,
            }
        }
        let _ = stdin_eof_tx.send(());
    });

    let listener = TcpListener::bind("127.0.0.1:0")
        .await
        .context("bind loopback control port")?;
    let bound_port = listener.local_addr().context("read bound address")?.port();

    let app = build_router(Arc::clone(&runtime), bound_port);
    let handshake = runtime.handshake(bound_port);
    let hs_line = serde_json::to_string(&handshake).context("encode handshake JSON")?;
    {
        let mut out = std::io::stdout().lock();
        writeln!(out, "{hs_line}").context("write handshake to stdout")?;
        out.flush().context("flush handshake stdout")?;
    }
    info!("nagare-rqbit listening on 127.0.0.1:{bound_port}");

    let shutdown_signal = async move {
        tokio::select! {
            _ = stdin_eof_rx => {
                info!("stdin EOF received, shutting down");
            }
            _ = wait_termination_signal() => {
                info!("termination signal received, shutting down");
            }
        }
        runtime.shutdown().await;
    };

    axum::serve(listener, app)
        .with_graceful_shutdown(shutdown_signal)
        .await
        .map_err(|err| {
            warn!("control server exited with error: {err}");
            err
        })
        .context("serve control HTTP API")?;

    Ok(())
}

async fn wait_termination_signal() {
    #[cfg(unix)]
    {
        use tokio::signal::unix::{SignalKind, signal};
        let mut term = signal(SignalKind::terminate()).ok();
        let ctrl_c = tokio::signal::ctrl_c();
        match term.as_mut() {
            Some(t) => {
                tokio::select! {
                    _ = ctrl_c => {}
                    _ = t.recv() => {}
                }
            }
            None => {
                let _ = ctrl_c.await;
            }
        }
    }
    #[cfg(not(unix))]
    {
        let _ = tokio::signal::ctrl_c().await;
    }
}
