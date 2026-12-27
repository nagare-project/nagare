use std::collections::HashSet;
use std::sync::atomic::Ordering;

use librqbit::{AddTorrent, AddTorrentOptions};
use nagare_rqbit::PROTOCOL_VERSION;
use nagare_rqbit::runtime::{NagareRuntime, StartupConfig};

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

fn make_single_file_torrent(name: &str, piece_len: usize, data: &[u8]) -> Vec<u8> {
    let mut pieces = Vec::new();
    for chunk in data.chunks(piece_len) {
        pieces.extend_from_slice(&sha1_digest(chunk));
    }

    let mut info = Vec::new();
    info.push(b'd');
    bencode_bytes(&mut info, b"length");
    info.extend_from_slice(format!("i{}e", data.len()).as_bytes());
    bencode_bytes(&mut info, b"name");
    bencode_bytes(&mut info, name.as_bytes());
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

fn test_cfg(tmp: &std::path::Path, boot: &str) -> StartupConfig {
    StartupConfig {
        protocol: PROTOCOL_VERSION,
        instance: format!("inst-{boot}"),
        token: "t".repeat(64),
        stream_dir: tmp
            .join(format!("cache/rqbit-v2/stream/{boot}"))
            .to_string_lossy()
            .into_owned(),
        download_dir: tmp
            .join("data/rqbit-v2/jobs")
            .to_string_lossy()
            .into_owned(),
        download_state_dir: tmp
            .join("data/rqbit-v2/state")
            .to_string_lossy()
            .into_owned(),
        download_dht_dir: tmp.join("data/rqbit-v2/dht").to_string_lossy().into_owned(),
        download_listen_port: 0,
        port_forwarding: false,
        build: String::new(),
        offline: true,
        fd_limit: Some(16),
    }
}

async fn wait_initial_check(handle: &librqbit::ManagedTorrent) -> u64 {
    let deadline = tokio::time::Instant::now() + std::time::Duration::from_secs(15);
    loop {
        let stats = handle.stats();
        if !matches!(
            stats.state,
            librqbit::TorrentStatsState::Initializing { .. }
        ) {
            return stats.progress_bytes;
        }
        assert!(
            tokio::time::Instant::now() < deadline,
            "initial_check timed out"
        );
        tokio::time::sleep(std::time::Duration::from_millis(25)).await;
    }
}

#[tokio::test]
async fn fresh_clean_dirty_marker_bitv_persistence_and_quarantine() {
    let tmp = tempfile::tempdir().unwrap();
    let state_dir = tmp.path().join("data/rqbit-v2/state");
    let jobs_dir = tmp.path().join("data/rqbit-v2/jobs");
    std::fs::create_dir_all(&jobs_dir).unwrap();

    let piece_len = 256 * 1024;
    let payload = vec![0x3Cu8; piece_len * 4];
    std::fs::write(jobs_dir.join("ep.bin"), &payload[..piece_len * 3]).unwrap();
    let torrent = make_single_file_torrent("ep.bin", piece_len, &payload);

    // 1. Brand-new install (no state dir yet): dirty_boot MUST be false and .bitv MUST be persisted.
    let rt1 = NagareRuntime::new(test_cfg(tmp.path(), "boot-1")).unwrap();
    assert!(!rt1.dirty_boot.load(Ordering::Acquire));
    let dl1 = rt1.ensure_download_api().await.unwrap();
    assert!(!rt1.dirty_boot.load(Ordering::Acquire));
    let h1 = dl1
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
    let hash_hex = format!("{:?}", h1.info_hash());
    assert_eq!(wait_initial_check(&h1).await, (piece_len * 3) as u64);
    let bitv_path = state_dir.join(format!("{hash_hex}.bitv"));
    assert!(bitv_path.exists(), "fresh boot must persist .bitv");
    rt1.shutdown().await;

    let marker: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state_dir.join("clean.marker")).unwrap()).unwrap();
    assert_eq!(marker["clean"], true);

    // 2. Clean reboot: dirty_boot == false and quarantine count matches unpermitted persisted record.
    let rt2 = NagareRuntime::new(test_cfg(tmp.path(), "boot-2")).unwrap();
    assert!(!rt2.dirty_boot.load(Ordering::Acquire));
    assert_eq!(
        rt2.inspect_quarantined_downloads(&HashSet::new()).unwrap(),
        1
    );
    rt2.shutdown().await;

    // 3. Simulate crash: write clean=false AND poison .bitv to all zeros.
    //    If download_slot is NEVER opened, shutdown() MUST preserve clean=false!
    std::fs::write(
        state_dir.join("clean.marker"),
        r#"{"version":1,"clean":false}"#,
    )
    .unwrap();
    std::fs::write(&bitv_path, [0u8; 1]).unwrap();
    let rt3_unopened = NagareRuntime::new(test_cfg(tmp.path(), "boot-3")).unwrap();
    assert!(rt3_unopened.dirty_boot.load(Ordering::Acquire));
    rt3_unopened.shutdown().await;
    let marker_after_unopened: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state_dir.join("clean.marker")).unwrap()).unwrap();
    assert_eq!(
        marker_after_unopened["clean"], false,
        "dirty boot without opening download session must keep clean=false"
    );

    // 3b. Opening download session on dirty boot WITHOUT re-checking the persisted torrent
    //     MUST also keep clean=false on shutdown!
    let rt3b = NagareRuntime::new(test_cfg(tmp.path(), "boot-3b")).unwrap();
    assert!(rt3b.dirty_boot.load(Ordering::Acquire));
    let _ = rt3b.ensure_download_api().await.unwrap();
    rt3b.shutdown().await;
    let marker_after_unchecked: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state_dir.join("clean.marker")).unwrap()).unwrap();
    assert_eq!(
        marker_after_unchecked["clean"], false,
        "dirty boot without rechecking persisted torrent must keep clean=false"
    );

    // 4. Dirty boot opening download session: must ignore poisoned .bitv, recheck all 3 pieces,
    //    and STILL persist a fresh valid .bitv during the same session!
    let rt4 = NagareRuntime::new(test_cfg(tmp.path(), "boot-4")).unwrap();
    assert!(rt4.dirty_boot.load(Ordering::Acquire));
    let dl4 = rt4.ensure_download_api().await.unwrap();
    let h4 = dl4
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
    assert_eq!(wait_initial_check(&h4).await, (piece_len * 3) as u64);
    assert_eq!(
        std::fs::read(&bitv_path).unwrap()[0],
        0b1110_0000,
        "dirty boot must re-persist verified .bitv within the same session"
    );
    rt4.shutdown().await;

    let marker_after_resolved: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state_dir.join("clean.marker")).unwrap()).unwrap();
    assert_eq!(marker_after_resolved["clean"], true);

    // 5. Corrupt session.json MUST return an error from inspect_quarantined_downloads.
    std::fs::write(state_dir.join("session.json"), "{not-valid-json").unwrap();
    let rt5 = NagareRuntime::new(test_cfg(tmp.path(), "boot-5")).unwrap();
    assert!(rt5.inspect_quarantined_downloads(&HashSet::new()).is_err());
    rt5.shutdown().await;
}

#[tokio::test]
async fn piece_regression_within_one_piece_across_256k_1m_4m_offline_reverify() {
    let mut max_regression = 0u64;
    for piece_len in [256 * 1024usize, 1024 * 1024usize, 4 * 1024 * 1024usize] {
        let tmp = tempfile::tempdir().unwrap();
        let jobs_dir = tmp.path().join("data/rqbit-v2/jobs");
        let state_dir = tmp.path().join("data/rqbit-v2/state");
        std::fs::create_dir_all(&jobs_dir).unwrap();
        std::fs::create_dir_all(&state_dir).unwrap();

        let total_len = piece_len * 4;
        let payload = vec![0x5Au8; total_len];
        let mut partial = payload[..piece_len * 3].to_vec();
        partial.extend(std::iter::repeat_n(0xFFu8, piece_len / 2));
        std::fs::write(jobs_dir.join("sample.bin"), &partial).unwrap();

        let torrent = make_single_file_torrent("sample.bin", piece_len, &payload);
        // Simulate dirty exit by writing clean=false before boot.
        std::fs::write(
            state_dir.join("clean.marker"),
            r#"{"version":1,"clean":false}"#,
        )
        .unwrap();

        let rt = NagareRuntime::new(test_cfg(tmp.path(), "reverify")).unwrap();
        assert!(rt.dirty_boot.load(Ordering::Acquire));
        let dl = rt.ensure_download_api().await.unwrap();
        let handle = dl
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

        let verified_bytes = wait_initial_check(&handle).await;
        let expected_verified = (piece_len * 3) as u64;
        let missing = expected_verified.saturating_sub(verified_bytes);
        let regression_pieces = missing.div_ceil(piece_len as u64);
        max_regression = max_regression.max(regression_pieces);
        assert!(
            regression_pieces <= 1,
            "piece_len={piece_len}: expected >= {expected_verified}, got {verified_bytes} (regressed {regression_pieces} pieces)"
        );
        rt.shutdown().await;
    }
    println!("NAGARE_GATE_METRIC crash_recovery=max_regression_pieces={max_regression},samples=3");
}
