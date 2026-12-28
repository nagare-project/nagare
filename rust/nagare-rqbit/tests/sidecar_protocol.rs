use std::io::{BufRead, BufReader, Write};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

use nagare_rqbit::{BUILD_ID, PROTOCOL_VERSION};

#[tokio::test]
async fn binary_stdin_handshake_health_and_eof_shutdown() {
    let bin = env!("CARGO_BIN_EXE_nagare-rqbit");
    let tmp = tempfile::tempdir().unwrap();
    let token = "f".repeat(64);
    let instance = "inst-bin-test";

    let mut child = Command::new(bin)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn nagare-rqbit");

    let cfg = serde_json::json!({
        "protocol": PROTOCOL_VERSION,
        "instance": instance,
        "token": token,
        "stream_dir": tmp.path().join("cache/rqbit-v2/stream/boot-1"),
        "download_dir": tmp.path().join("data/rqbit-v2/jobs"),
        "download_state_dir": tmp.path().join("data/rqbit-v2/state"),
        "download_dht_dir": tmp.path().join("data/rqbit-v2/dht"),
        "download_listen_port": 0,
        "port_forwarding": false,
        "offline": true
    });

    let mut stdin = child.stdin.take().unwrap();
    writeln!(stdin, "{cfg}").unwrap();
    stdin.flush().unwrap();

    let stdout = child.stdout.take().unwrap();
    let mut line = String::new();
    BufReader::new(stdout).read_line(&mut line).unwrap();
    let hs: serde_json::Value = serde_json::from_str(line.trim()).expect("valid handshake JSON");
    assert_eq!(hs["protocol"], PROTOCOL_VERSION);
    assert_eq!(hs["instance"], instance);
    assert_eq!(hs["build"], BUILD_ID);
    let port = hs["port"].as_u64().expect("port number");
    assert!(port > 0 && port <= 65535);

    let client = reqwest::Client::new();
    let resp = client
        .get(format!("http://127.0.0.1:{port}/admin/health"))
        .header("X-Nagare-Token", &token)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);
    let body: serde_json::Value = resp.json().await.unwrap();
    assert_eq!(body["stream"]["state"], "idle");
    assert_eq!(body["download"]["state"], "idle");
    assert_eq!(body["recovery"]["state"], "awaiting_reconcile");

    // Closing stdin triggers graceful exit.
    drop(stdin);
    let deadline = Instant::now() + Duration::from_secs(5);
    let status = loop {
        if let Some(s) = child.try_wait().unwrap() {
            break s;
        }
        assert!(
            Instant::now() < deadline,
            "nagare-rqbit did not exit after stdin EOF"
        );
        std::thread::sleep(Duration::from_millis(25));
    };
    assert!(status.success(), "expected exit 0, got {status}");
}

#[test]
fn binary_rejects_bad_protocol_version() {
    let bin = env!("CARGO_BIN_EXE_nagare-rqbit");
    let tmp = tempfile::tempdir().unwrap();
    let mut child = Command::new(bin)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn nagare-rqbit");
    let cfg = serde_json::json!({
        "protocol": 99,
        "instance": "inst-bad",
        "token": "a".repeat(64),
        "stream_dir": tmp.path().join("s"),
        "download_dir": tmp.path().join("d")
    });
    let mut stdin = child.stdin.take().unwrap();
    writeln!(stdin, "{cfg}").unwrap();
    drop(stdin);
    let out = child.wait_with_output().unwrap();
    assert!(!out.status.success());
    assert!(out.stdout.is_empty(), "must not emit handshake on error");
    assert!(!String::from_utf8_lossy(&out.stderr).contains(&"a".repeat(64)));
}

#[cfg(unix)]
#[tokio::test]
async fn binary_sigterm_with_open_stdin_exits_quickly_and_writes_clean_marker() {
    let bin = env!("CARGO_BIN_EXE_nagare-rqbit");
    let tmp = tempfile::tempdir().unwrap();
    let state_dir = tmp.path().join("data/rqbit-v2/state");
    std::fs::create_dir_all(&state_dir).unwrap();
    let token = "e".repeat(64);
    let instance = "inst-sigterm-test";

    let mut child = Command::new(bin)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn nagare-rqbit");

    let cfg = serde_json::json!({
        "protocol": PROTOCOL_VERSION,
        "instance": instance,
        "token": token,
        "stream_dir": tmp.path().join("cache/rqbit-v2/stream/boot-term"),
        "download_dir": tmp.path().join("data/rqbit-v2/jobs"),
        "download_state_dir": state_dir,
        "download_dht_dir": tmp.path().join("data/rqbit-v2/dht"),
        "download_listen_port": 0,
        "port_forwarding": false,
        "offline": true
    });

    let mut stdin = child.stdin.take().unwrap();
    writeln!(stdin, "{cfg}").unwrap();
    stdin.flush().unwrap();

    let stdout = child.stdout.take().unwrap();
    let mut line = String::new();
    BufReader::new(stdout).read_line(&mut line).unwrap();
    let hs: serde_json::Value = serde_json::from_str(line.trim()).expect("valid handshake JSON");
    assert_eq!(hs["instance"], instance);
    let port = hs["port"].as_u64().expect("port number");

    let client = reqwest::Client::new();
    let resp = client
        .get(format!("http://127.0.0.1:{port}/admin/health"))
        .header("X-Nagare-Token", &token)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), 200);

    // Keep stdin open across SIGTERM to confirm no pending blocking stdin read stalls shutdown.
    let start = Instant::now();
    let pid = child.id() as libc::pid_t;
    let rc = unsafe { libc::kill(pid, libc::SIGTERM) };
    assert_eq!(rc, 0, "kill(SIGTERM) failed");

    let deadline = start + Duration::from_secs(2);
    let status = loop {
        if let Some(s) = child.try_wait().unwrap() {
            break s;
        }
        assert!(
            Instant::now() < deadline,
            "nagare-rqbit did not exit within 2s after SIGTERM with open stdin"
        );
        std::thread::sleep(Duration::from_millis(20));
    };
    drop(stdin);
    assert!(status.success(), "expected exit 0, got {status}");

    let marker_bytes = std::fs::read(state_dir.join("clean.marker")).expect("read clean.marker");
    let marker: serde_json::Value =
        serde_json::from_slice(&marker_bytes).expect("valid clean.marker JSON");
    assert_eq!(marker["version"], 1);
    assert_eq!(marker["clean"], true);
}
