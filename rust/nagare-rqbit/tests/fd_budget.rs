use std::any::TypeId;
use std::sync::Arc;

use librqbit::storage::filesystem::{BoundedFdPool, FilesystemStorageFactory};
use librqbit::storage::{StorageFactoryExt, TorrentStorage};
use librqbit::{AddTorrent, AddTorrentOptions, Session, SessionOptions, SessionPersistenceConfig};
use nagare_rqbit::PROTOCOL_VERSION;
use nagare_rqbit::runtime::{NagareRuntime, SCOPE_DOWNLOAD_ID, SCOPE_STREAM_ID, StartupConfig};

/// Build a valid single-file or multi-file v1 `.torrent` payload in memory.
fn sha1_digest(data: &[u8]) -> [u8; 20] {
    let mut h0: u32 = 0x6745_2301;
    let mut h1: u32 = 0xefcd_ab89;
    let mut h2: u32 = 0x98ba_dcfe;
    let mut h3: u32 = 0x1032_5476;
    let mut h4: u32 = 0xc3d2_e1f0;

    let bit_len = (data.len() as u64) * 8;
    let mut padded = data.to_vec();
    padded.push(0x80);
    while (padded.len() % 64) != 56 {
        padded.push(0);
    }
    padded.extend_from_slice(&bit_len.to_be_bytes());

    for chunk in padded.as_chunks::<64>().0 {
        let mut w = [0u32; 80];
        for i in 0..16 {
            w[i] = u32::from_be_bytes([
                chunk[i * 4],
                chunk[i * 4 + 1],
                chunk[i * 4 + 2],
                chunk[i * 4 + 3],
            ]);
        }
        for i in 16..80 {
            w[i] = (w[i - 3] ^ w[i - 8] ^ w[i - 14] ^ w[i - 16]).rotate_left(1);
        }
        let (mut a, mut b, mut c, mut d, mut e) = (h0, h1, h2, h3, h4);
        for (i, &wi) in w.iter().enumerate() {
            let (f, k) = match i {
                0..=19 => ((b & c) | ((!b) & d), 0x5a82_7999u32),
                20..=39 => (b ^ c ^ d, 0x6ed9_eba1u32),
                40..=59 => ((b & c) | (b & d) | (c & d), 0x8f1b_bcdcu32),
                _ => (b ^ c ^ d, 0xca62_c1d6u32),
            };
            let temp = a
                .rotate_left(5)
                .wrapping_add(f)
                .wrapping_add(e)
                .wrapping_add(k)
                .wrapping_add(wi);
            e = d;
            d = c;
            c = b.rotate_left(30);
            b = a;
            a = temp;
        }
        h0 = h0.wrapping_add(a);
        h1 = h1.wrapping_add(b);
        h2 = h2.wrapping_add(c);
        h3 = h3.wrapping_add(d);
        h4 = h4.wrapping_add(e);
    }

    let mut out = [0u8; 20];
    out[0..4].copy_from_slice(&h0.to_be_bytes());
    out[4..8].copy_from_slice(&h1.to_be_bytes());
    out[8..12].copy_from_slice(&h2.to_be_bytes());
    out[12..16].copy_from_slice(&h3.to_be_bytes());
    out[16..20].copy_from_slice(&h4.to_be_bytes());
    out
}

fn bencode_bytes(out: &mut Vec<u8>, b: &[u8]) {
    out.extend_from_slice(format!("{}:", b.len()).as_bytes());
    out.extend_from_slice(b);
}

fn make_multi_file_torrent(piece_len: usize, files: &[(&str, Vec<u8>)]) -> Vec<u8> {
    let mut concat = Vec::new();
    for (_, data) in files {
        concat.extend_from_slice(data);
    }
    let mut pieces = Vec::new();
    for chunk in concat.chunks(piece_len) {
        pieces.extend_from_slice(&sha1_digest(chunk));
    }

    let mut info = Vec::new();
    info.push(b'd');
    bencode_bytes(&mut info, b"files");
    info.push(b'l');
    for (rel, data) in files {
        info.push(b'd');
        bencode_bytes(&mut info, b"length");
        info.extend_from_slice(format!("i{}e", data.len()).as_bytes());
        bencode_bytes(&mut info, b"path");
        info.push(b'l');
        for part in rel.split('/') {
            bencode_bytes(&mut info, part.as_bytes());
        }
        info.push(b'e');
        info.push(b'e');
    }
    info.push(b'e');
    bencode_bytes(&mut info, b"name");
    bencode_bytes(&mut info, b"pack");
    bencode_bytes(&mut info, b"piece length");
    info.extend_from_slice(format!("i{piece_len}e").as_bytes());
    bencode_bytes(&mut info, b"pieces");
    bencode_bytes(&mut info, &pieces);
    info.push(b'e');

    let mut root = Vec::new();
    root.push(b'd');
    bencode_bytes(&mut root, b"info");
    root.extend_from_slice(&info);
    root.push(b'e');
    root
}

async fn wait_initial_check_done(handle: &librqbit::ManagedTorrent, expected_bytes: u64) {
    let deadline = tokio::time::Instant::now() + std::time::Duration::from_secs(20);
    loop {
        let stats = handle.stats();
        if !matches!(
            stats.state,
            librqbit::TorrentStatsState::Initializing { .. }
        ) {
            assert_eq!(
                stats.progress_bytes, expected_bytes,
                "initial_check verified {} of {} bytes",
                stats.progress_bytes, expected_bytes
            );
            return;
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "initial_check timed out"
        );
        tokio::time::sleep(std::time::Duration::from_millis(25)).await;
    }
}

#[tokio::test]
async fn dual_sessions_share_bounded_fd_pool_on_1001_file_pack() {
    let tmp = tempfile::tempdir().unwrap();
    let stream_dir = tmp.path().join("cache/rqbit-v2/stream/boot-1");
    let download_dir = tmp.path().join("data/rqbit-v2/jobs");
    let cfg = StartupConfig {
        protocol: PROTOCOL_VERSION,
        instance: "inst-fd-test".to_owned(),
        token: "t".repeat(64),
        stream_dir: stream_dir.to_string_lossy().into_owned(),
        download_dir: download_dir.to_string_lossy().into_owned(),
        download_state_dir: tmp
            .path()
            .join("data/rqbit-v2/state")
            .to_string_lossy()
            .into_owned(),
        download_dht_dir: tmp
            .path()
            .join("data/rqbit-v2/dht")
            .to_string_lossy()
            .into_owned(),
        download_listen_port: 0,
        port_forwarding: false,
        build: String::new(),
        offline: true,
        fd_limit: Some(12),
    };

    // 1 video + 1,000 attachments spanning piece boundaries.
    let mut specs: Vec<(String, Vec<u8>)> = Vec::with_capacity(1001);
    specs.push(("video.mkv".to_owned(), vec![0xABu8; 64 * 1024]));
    for i in 0..1000 {
        specs.push((format!("att/f_{i:04}.bin"), vec![(i % 251) as u8; 1024]));
    }
    let total_bytes: u64 = specs.iter().map(|(_, d)| d.len() as u64).sum();
    let refs: Vec<(&str, Vec<u8>)> = specs.iter().map(|(n, d)| (n.as_str(), d.clone())).collect();
    let torrent = make_multi_file_torrent(16 * 1024, &refs);

    // Pre-populate real files in both isolated session output directories so initial_check
    // truly opens and hashes all 1,001 files under the shared cap of 12.
    for root in [stream_dir.join("pack"), download_dir.join("pack")] {
        for (rel, data) in &specs {
            let p = root.join(rel);
            std::fs::create_dir_all(p.parent().unwrap()).unwrap();
            std::fs::write(&p, data).unwrap();
        }
    }

    let rt = NagareRuntime::new(cfg).unwrap();
    let stream_api = rt.ensure_stream_api().await.unwrap();
    let dl_api = rt.ensure_download_api().await.unwrap();

    let s_handle = stream_api
        .session()
        .add_torrent(
            AddTorrent::from_bytes(torrent.clone()),
            Some(AddTorrentOptions {
                paused: true,
                overwrite: true,
                ..Default::default()
            }),
        )
        .await
        .unwrap()
        .into_handle()
        .unwrap();
    let d_handle = dl_api
        .session()
        .add_torrent(
            AddTorrent::from_bytes(torrent),
            Some(AddTorrentOptions {
                paused: true,
                overwrite: true,
                ..Default::default()
            }),
        )
        .await
        .unwrap()
        .into_handle()
        .unwrap();

    assert_eq!(s_handle.id(), 0);
    assert_eq!(d_handle.id(), 0);

    tokio::join!(
        wait_initial_check_done(&s_handle, total_bytes),
        wait_initial_check_done(&d_handle, total_bytes),
    );

    let stats = rt.fd_pool.stats();
    assert!(
        stats.peak_open > 0 && stats.peak_open <= 12,
        "shared FD pool peak {} must be in 1..=12",
        stats.peak_open
    );
    assert_eq!(stats.active_leases, 0);

    let health = rt.health().await;
    assert_eq!(health.fd_pool.cap, 12);
    assert!(health.fd_pool.peak > 0 && health.fd_pool.peak <= 12);

    rt.shutdown().await;
    assert_eq!(rt.fd_pool.stats().open_now, 0);
    assert_eq!(rt.fd_pool.stats().active_leases, 0);
    let marker: serde_json::Value = serde_json::from_slice(
        &std::fs::read(tmp.path().join("data/rqbit-v2/state/clean.marker")).unwrap(),
    )
    .unwrap();
    assert_eq!(marker["clean"], true);

    // Verify pooled FilesystemStorageFactory retains exact TypeId for session persistence.
    let pool = BoundedFdPool::new(8);
    let f1 = FilesystemStorageFactory::with_fd_pool(Arc::clone(&pool), SCOPE_STREAM_ID).boxed();
    assert!(f1.is_type_id(TypeId::of::<FilesystemStorageFactory>()));

    let s2 = Session::new_with_opts(
        tmp.path().join("s2"),
        SessionOptions {
            dht: None,
            disable_trackers: true,
            disable_local_service_discovery: true,
            listen: None,
            persistence: Some(SessionPersistenceConfig::Json {
                folder: Some(tmp.path().join("s2_state")),
            }),
            skip_persistence_auto_restore: true,
            propagate_persistence_errors: true,
            default_storage_factory: Some(
                FilesystemStorageFactory::with_fd_pool(Arc::clone(&pool), SCOPE_DOWNLOAD_ID)
                    .boxed(),
            ),
            ..Default::default()
        },
    )
    .await
    .unwrap();
    s2.stop().await;

    let _: fn(&dyn TorrentStorage) = |_| {};
    println!(
        "NAGARE_GATE_METRIC fd_budget=peak_open={},open_now={},cap={}",
        stats.peak_open,
        rt.fd_pool.stats().open_now,
        stats.cap
    );
}
