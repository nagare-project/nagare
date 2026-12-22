package torrentstream

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anacrolix/torrent"
	pp "github.com/anacrolix/torrent/peer_protocol"
	"github.com/anacrolix/torrent/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTTLIPBlocklistUnmapsIPv4MappedIPv6AndExpires(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	now := time.Unix(1_700_000_000, 0)
	var clockMu sync.Mutex
	bl := NewTTLIPBlocklist(ctx, 90*time.Minute, 10_000)
	bl.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	assert.True(t, bl.Block(net.ParseIP("198.51.100.7"), "peerid:-XL"))
	assert.Equal(t, 1, bl.NumRanges())

	// Lookup via IPv4 and via IPv4-mapped IPv6 both match.
	r4, ok4 := bl.Lookup(net.ParseIP("198.51.100.7"))
	require.True(t, ok4)
	assert.Equal(t, "peerid:-XL", r4.Description)

	mapped := net.ParseIP("::ffff:198.51.100.7").To16()
	r6, ok6 := bl.Lookup(mapped)
	require.True(t, ok6)
	assert.Equal(t, "peerid:-XL", r6.Description)

	// Blocking via IPv4-mapped IPv6 normalizes to IPv4.
	assert.True(t, bl.Block(net.ParseIP("::ffff:203.0.113.8").To16(), "client:thunder"))
	_, ok := bl.Lookup(net.ParseIP("203.0.113.8"))
	assert.True(t, ok)
	assert.Equal(t, 2, bl.NumRanges())

	// Advance clock past 90m TTL: lookups miss immediately without waiting for GC ticker.
	clockMu.Lock()
	now = now.Add(90*time.Minute + time.Second)
	clockMu.Unlock()

	_, ok = bl.Lookup(net.ParseIP("198.51.100.7"))
	assert.False(t, ok)
	_, ok = bl.Lookup(net.ParseIP("::ffff:198.51.100.7"))
	assert.False(t, ok)
	assert.Zero(t, bl.NumRanges())
	assert.Equal(t, 2, bl.Prune())

	cancel()
	<-bl.gcDone
}

func TestTTLIPBlocklistCapacityEvictsExpiredFirstThenOldest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	now := time.Unix(1_700_000_000, 0)
	bl := NewTTLIPBlocklist(ctx, 10*time.Minute, 3)
	bl.now = func() time.Time { return now }

	bl.Block(net.ParseIP("198.51.100.1"), "a")
	now = now.Add(5 * time.Minute)
	bl.Block(net.ParseIP("198.51.100.2"), "b")
	bl.Block(net.ParseIP("198.51.100.3"), "c")

	// Advance 6m: .1 expired (11m old), .2 & .3 still live (6m old).
	now = now.Add(6 * time.Minute)
	bl.Block(net.ParseIP("198.51.100.4"), "d")

	_, ok1 := bl.Lookup(net.ParseIP("198.51.100.1"))
	_, ok2 := bl.Lookup(net.ParseIP("198.51.100.2"))
	_, ok3 := bl.Lookup(net.ParseIP("198.51.100.3"))
	_, ok4 := bl.Lookup(net.ParseIP("198.51.100.4"))
	assert.False(t, ok1)
	assert.True(t, ok2)
	assert.True(t, ok3)
	assert.True(t, ok4)

	// Now all 3 (.2, .3, .4) are live; inserting .5 evicts oldest (.2).
	now = now.Add(time.Minute)
	bl.Block(net.ParseIP("198.51.100.5"), "e")
	_, ok2 = bl.Lookup(net.ParseIP("198.51.100.2"))
	_, ok3 = bl.Lookup(net.ParseIP("198.51.100.3"))
	_, ok4 = bl.Lookup(net.ParseIP("198.51.100.4"))
	_, ok5 := bl.Lookup(net.ParseIP("198.51.100.5"))
	assert.False(t, ok2)
	assert.True(t, ok3)
	assert.True(t, ok4)
	assert.True(t, ok5)
}

func TestTTLIPBlocklistDefault10kCap(t *testing.T) {
	bl := NewTTLIPBlocklist(nil, 0, 0)
	assert.Equal(t, defaultBlocklistTTL, bl.ttl)
	assert.Equal(t, defaultBlocklistMaxEntries, bl.maxEntries)

	for i := 0; i < 10_050; i++ {
		ip := net.IPv4(198, 51, byte(i>>8), byte(i&0xff))
		require.True(t, bl.Block(ip, "cap"))
	}
	assert.Equal(t, 10_000, bl.NumRanges())
	// Oldest entries (0..49) evicted; newest (50..10049) kept.
	_, oldOK := bl.Lookup(net.IPv4(198, 51, 0, 0))
	_, newOK := bl.Lookup(net.IPv4(198, 51, byte(10_049>>8), byte(10_049&0xff)))
	assert.False(t, oldOK)
	assert.True(t, newOK)
}

func TestPeerFilterBuiltInRulesAccuracy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pf := NewPeerFilter(ctx, nil, "")
	defer func() {
		cancel()
		pf.Wait()
	}()

	blockedPeers := []struct {
		peerID     string
		clientName string
	}{
		{"-XL0012-123456789012", ""},
		{"-SD0100-123456789012", ""},
		{"-XF0100-123456789012", ""},
		{"-QD0100-123456789012", ""},
		{"-BN0001-123456789012", ""},
		{"-DL3760-123456789012", ""},
		{"-GT0002-123456789012", ""},
		{"-XX0001-123456789012", "Xunlei 7.9"},
		{"-XX0001-123456789012", "Thunder/1.0"},
		{"-XX0001-123456789012", "QQDownload 4.0"},
		{"-XX0001-123456789012", "XuanFeng/2.0"},
		{"-XX0001-123456789012", "BaiduNetdisk"},
		{"-XX0001-123456789012", "BitSpirit/3.6"},
		{"-XX0001-123456789012", "-GT0002-"},
	}
	for _, tc := range blockedPeers {
		_, matched := pf.matchPeer([]byte(tc.peerID), tc.clientName)
		assert.True(t, matched, "expected blocked: peerID=%q client=%q", tc.peerID, tc.clientName)
	}

	allowedPeers := []struct {
		peerID     string
		clientName string
	}{
		{"-qB4630-abcdef123456", "qBittorrent/4.6.3"},
		{"-TR4050-abcdef123456", "Transmission 4.0.5"},
		{"-DE211s-abcdef123456", "Deluge 2.1.1"},
		{"-LT2090-abcdef123456", "libtorrent (Rasterbar) 2.0.9"},
		{"-rQ0001-abcdef123456", "rqbit 7.0"},
		{"-NG0100-abcdef123456", "Nagare dev"},
		{"-GT0003-abcdef123456", "anacrolix/torrent v1.62.0"},
	}
	for _, tc := range allowedPeers {
		_, matched := pf.matchPeer([]byte(tc.peerID), tc.clientName)
		assert.False(t, matched, "legitimate client must not be blocked: peerID=%q client=%q", tc.peerID, tc.clientName)
	}
}

func TestPeerFilterURLValidationSSRFAndLimits(t *testing.T) {
	badURLs := []string{
		"http://example.com/rules.txt",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://user:pass@example.com/rules.txt",
		"https://localhost/rules.txt",
		"https://sub.localhost/rules.txt",
		"https://printer.local/rules.txt",
		"https://127.0.0.1/rules.txt",
		"https://10.0.0.1/rules.txt",
		"https://172.16.0.1/rules.txt",
		"https://192.168.1.1/rules.txt",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/rules.txt",
		"https://[::ffff:127.0.0.1]/rules.txt",
		"https://intranet/rules.txt",
		"https://2130706433/rules.txt",
		"https://0x7f000001/rules.txt",
		"https://example.com/" + strings.Repeat("a", 2050),
	}
	for _, u := range badURLs {
		assert.Error(t, validatePeerFilterURL(u), "must reject %q", u)
	}
	assert.NoError(t, validatePeerFilterURL("https://example.com/rules.txt"))

	// Guarded dialer rejects loopback/private/link-local resolved addresses.
	_, err := guardedTorrentDial(context.Background(), "tcp", "127.0.0.1:443")
	require.Error(t, err)
	_, err = guardedTorrentDial(context.Background(), "tcp", "169.254.169.254:443")
	require.Error(t, err)
	_, err = guardedTorrentDial(context.Background(), "tcp", "[::1]:443")
	require.Error(t, err)
}

func TestPeerFilterRemoteRulesFetchCacheAndCaps(t *testing.T) {
	var hits atomic.Int32
	var bodyMode atomic.Int32

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch bodyMode.Load() {
		case 0:
			// Mix of valid rules, invalid regex, comments, and > 200 rules.
			var b strings.Builder
			b.WriteString("# comment\n")
			b.WriteString("peerid:-ZZ01\n")
			b.WriteString("regex:(?i)badleech\n")
			b.WriteString("regex:[unclosed-invalid\n")
			b.WriteString("-YY02\n")
			for i := 0; i < 210; i++ {
				fmt.Fprintf(&b, "regex:ExtraBadClient%03d\n", i)
			}
			_, _ = w.Write([]byte(b.String()))
		case 1:
			// > 1 MiB response body
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(make([]byte, maxRuleResponseBytes+128))
		}
	}))
	defer srv.Close()

	// Point URL at a public domain while routing requests to srv via custom httpClient.
	const ruleURL = "https://rules.example.com/anti-leech.txt"
	cacheDir := filepath.Join(t.TempDir(), "torrent-rules")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	now := time.Unix(1_700_000_000, 0)
	pf := NewPeerFilter(ctx, nil, cacheDir)
	pf.now = func() time.Time { return now }
	pf.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme = "https"
			cloned.URL.Host = strings.TrimPrefix(srv.URL, "https://")
			return srv.Client().Transport.RoundTrip(cloned)
		}),
	}

	require.NoError(t, pf.SetRuleURL(ruleURL))
	pf.fetchWg.Wait()
	assert.Equal(t, int32(1), hits.Load())

	_, ok1 := pf.matchPeer([]byte("-ZZ01-12345678901234"), "")
	_, ok2 := pf.matchPeer([]byte("-XX00-12345678901234"), "BadLeech 1.0")
	_, ok3 := pf.matchPeer([]byte("-YY02-12345678901234"), "")
	assert.True(t, ok1)
	assert.True(t, ok2)
	assert.True(t, ok3)

	// Cap at 200 total remote rules (3 above + 197 ExtraBadClient### => 0..196 kept, 197+ dropped).
	_, kept196 := pf.matchPeer([]byte("-XX00-12345678901234"), "ExtraBadClient196")
	_, dropped197 := pf.matchPeer([]byte("-XX00-12345678901234"), "ExtraBadClient197")
	assert.True(t, kept196)
	assert.False(t, dropped197)

	// 24h cache hit on a fresh PeerFilter instance within TTL does NOT hit network.
	pf2 := NewPeerFilter(ctx, nil, cacheDir)
	pf2.now = func() time.Time { return now.Add(23 * time.Hour) }
	pf2.httpClient = pf.httpClient
	require.NoError(t, pf2.SetRuleURL(ruleURL))
	pf2.fetchWg.Wait()
	assert.Equal(t, int32(1), hits.Load(), "24h cache hit must avoid network fetch")
	_, cachedMatch := pf2.matchPeer([]byte("-ZZ01-12345678901234"), "")
	assert.True(t, cachedMatch)

	// Oversized (> 1 MiB) fetch fails safely without overwriting existing rules.
	bodyMode.Store(1)
	pf2.now = func() time.Time { return now.Add(25 * time.Hour) }
	require.NoError(t, pf2.SetRuleURL(ruleURL))
	pf2.fetchWg.Wait()
	assert.Equal(t, int32(2), hits.Load())
	_, stillMatches := pf2.matchPeer([]byte("-ZZ01-12345678901234"), "")
	assert.True(t, stillMatches)

	// Clearing URL disables remote rules.
	require.NoError(t, pf2.SetRuleURL(""))
	_, afterClear := pf2.matchPeer([]byte("-ZZ01-12345678901234"), "")
	assert.False(t, afterClear)

	cancel()
	pf.Wait()
	pf2.Wait()
}

func TestPeerFilterChainedCallbacksAndAsyncCloseWorker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	bl := NewTTLIPBlocklist(ctx, 90*time.Minute, 100)
	pf := NewPeerFilter(ctx, bl, "")

	var lock sync.Mutex
	closedCh := make(chan *torrent.PeerConn, 4)
	pf.closePeer = func(pc *torrent.PeerConn) {
		// Acquiring lock proves closePeer runs asynchronously outside the callback lock.
		lock.Lock()
		defer lock.Unlock()
		closedCh <- pc
	}

	tc := torrent.NewDefaultClientConfig()
	pacer := installRequestPacer(tc)
	pf.install(tc)

	var peerID torrent.PeerID
	copy(peerID[:], "-qB4630-123456789012")
	pc := &torrent.PeerConn{
		Peer: torrent.Peer{
			RemoteAddr: torrent.StringAddr("198.51.100.42:51413"),
		},
		PeerID: peerID,
	}

	// Simulate anacrolix holding Client lock while invoking ReadExtendedHandshake.
	lock.Lock()
	tc.Callbacks.ReadExtendedHandshake(pc, &pp.ExtendedHandshakeMessage{
		V:    "Thunder 1.0",
		Reqq: 250,
	})
	lock.Unlock()

	// Both requestPacer and PeerFilter executed.
	pacer.mu.Lock()
	ps := pacer.peers[pc]
	pacer.mu.Unlock()
	require.NotNil(t, ps, "requestPacer must still receive ReadExtendedHandshake")
	assert.Equal(t, 250, ps.ceiling)

	r, blocked := bl.Lookup(net.ParseIP("198.51.100.42"))
	require.True(t, blocked, "PeerFilter must block matched peer IP")
	assert.Contains(t, r.Description, "client:")

	select {
	case got := <-closedCh:
		assert.Same(t, pc, got)
	case <-time.After(2 * time.Second):
		t.Fatal("async close worker did not close matched peer")
	}

	// Bounded queue drop check when close worker is paused.
	pauseGate := make(chan struct{})
	pf.closePeer = func(*torrent.PeerConn) { <-pauseGate }
	for i := 0; i < peerCloseQueueCap+20; i++ {
		pf.enqueueClose(&torrent.PeerConn{})
	}
	close(pauseGate)

	// Clean exit on ctx cancel.
	cancel()
	pf.Wait()
	<-bl.gcDone
}

func TestPeerFilterLiveTorrentClientDisconnectsLeecherWithoutDeadlock(t *testing.T) {
	seedDir := t.TempDir()
	_, mi, _ := buildTestTorrent(t, seedDir, "", testFile{name: "ep01.mkv", size: 512 * 1024})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bl := NewTTLIPBlocklist(ctx, 90*time.Minute, 100)
	pf := NewPeerFilter(ctx, bl, "")
	closedNotify := make(chan struct{}, 4)
	origClose := pf.closePeer
	pf.closePeer = func(pc *torrent.PeerConn) {
		origClose(pc)
		select {
		case closedNotify <- struct{}{}:
		default:
		}
	}

	recvDir := t.TempDir()
	tc := torrent.NewDefaultClientConfig()
	tc.DataDir = recvDir
	tc.DefaultStorage = newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   recvDir,
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	tc.NoDHT = true
	tc.DisableTrackers = true
	tc.DisablePEX = true
	tc.NoDefaultPortForwarding = true
	tc.DisableIPv6 = true
	tc.ListenPort = 0
	tc.Slogger = slog.New(slog.DiscardHandler)
	installRequestPacer(tc)
	applyTorrentHardening(tc, hardeningOptions{
		Version:     "test",
		IPBlocklist: bl,
		PeerFilter:  pf,
	})

	recvClient, err := torrent.NewClient(tc)
	require.NoError(t, err)
	defer recvClient.Close()

	recvTor, err := recvClient.AddTorrent(mi)
	require.NoError(t, err)

	// Start a seeder posing as Xunlei (-XL0012-) so PeerFilter rejects it.
	leechCfg := torrent.NewDefaultClientConfig()
	leechCfg.DataDir = seedDir
	leechCfg.Seed = true
	leechCfg.NoDHT = true
	leechCfg.DisableTrackers = true
	leechCfg.DisablePEX = true
	leechCfg.NoDefaultPortForwarding = true
	leechCfg.DisableIPv6 = true
	leechCfg.ListenPort = 0
	leechCfg.Bep20 = "-XL0012-"
	leechCfg.ExtendedHandshakeClientVersion = "Xunlei 7"
	leechCfg.Slogger = slog.New(slog.DiscardHandler)
	leechCfg.DefaultStorage = newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   seedDir,
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	leechClient, err := torrent.NewClient(leechCfg)
	require.NoError(t, err)
	defer leechClient.Close()
	leechTor, err := leechClient.AddTorrent(mi)
	require.NoError(t, err)
	<-leechTor.GotInfo()
	require.NoError(t, leechTor.VerifyData())

	recvTor.DownloadAll()
	recvTor.AddPeers([]torrent.PeerInfo{{
		Addr:    torrent.StringAddr(fmt.Sprintf("127.0.0.1:%d", leechClient.LocalPort())),
		Source:  torrent.PeerSourceDirect,
		Trusted: true,
	}})

	select {
	case <-closedNotify:
	case <-time.After(5 * time.Second):
		t.Fatal("leecher peer was not closed by live PeerFilter")
	}

	_, blocked := bl.Lookup(net.ParseIP("127.0.0.1"))
	assert.True(t, blocked, "matched peer IP must be recorded in TTLIPBlocklist")
	require.Eventually(t, func() bool {
		return recvTor.Stats().ActivePeers == 0
	}, 2*time.Second, 5*time.Millisecond, "closed leecher peer should be dropped from ActivePeers")

	// Also verify ReadExtendedHandshake path (client name match under Client lock).
	bl2 := NewTTLIPBlocklist(ctx, 90*time.Minute, 100)
	pf2 := NewPeerFilter(ctx, bl2, "")
	closedNotify2 := make(chan struct{}, 4)
	origClose2 := pf2.closePeer
	pf2.closePeer = func(pc *torrent.PeerConn) {
		origClose2(pc)
		select {
		case closedNotify2 <- struct{}{}:
		default:
		}
	}
	recvDir2 := t.TempDir()
	tc2 := torrent.NewDefaultClientConfig()
	tc2.DataDir = recvDir2
	tc2.DefaultStorage = newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   recvDir2,
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	tc2.NoDHT = true
	tc2.DisableTrackers = true
	tc2.DisablePEX = true
	tc2.NoDefaultPortForwarding = true
	tc2.DisableIPv6 = true
	tc2.ListenPort = 0
	tc2.Slogger = slog.New(slog.DiscardHandler)
	installRequestPacer(tc2)
	applyTorrentHardening(tc2, hardeningOptions{Version: "test", IPBlocklist: bl2, PeerFilter: pf2})
	recvClient2, err := torrent.NewClient(tc2)
	require.NoError(t, err)
	defer recvClient2.Close()
	recvTor2, err := recvClient2.AddTorrent(mi)
	require.NoError(t, err)

	leechCfg2 := torrent.NewDefaultClientConfig()
	leechCfg2.DataDir = seedDir
	leechCfg2.Seed = true
	leechCfg2.NoDHT = true
	leechCfg2.DisableTrackers = true
	leechCfg2.DisablePEX = true
	leechCfg2.NoDefaultPortForwarding = true
	leechCfg2.DisableIPv6 = true
	leechCfg2.ListenPort = 0
	leechCfg2.Bep20 = "-XX0001-"
	leechCfg2.ExtendedHandshakeClientVersion = "Thunder 1.0"
	leechCfg2.Slogger = slog.New(slog.DiscardHandler)
	leechCfg2.DefaultStorage = newCompatFileStorage(storage.NewFileClientOpts{
		ClientBaseDir:   seedDir,
		PieceCompletion: storage.NewMapPieceCompletion(),
	})
	leechClient2, err := torrent.NewClient(leechCfg2)
	require.NoError(t, err)
	defer leechClient2.Close()
	leechTor2, err := leechClient2.AddTorrent(mi)
	require.NoError(t, err)
	<-leechTor2.GotInfo()
	require.NoError(t, leechTor2.VerifyData())

	recvTor2.DownloadAll()
	recvTor2.AddPeers([]torrent.PeerInfo{{
		Addr:    torrent.StringAddr(fmt.Sprintf("127.0.0.1:%d", leechClient2.LocalPort())),
		Source:  torrent.PeerSourceDirect,
		Trusted: true,
	}})

	select {
	case <-closedNotify2:
	case <-time.After(5 * time.Second):
		t.Fatal("leecher peer was not closed via ReadExtendedHandshake")
	}
	_, blocked2 := bl2.Lookup(net.ParseIP("127.0.0.1"))
	assert.True(t, blocked2)
	require.Eventually(t, func() bool {
		return recvTor2.Stats().ActivePeers == 0
	}, 2*time.Second, 5*time.Millisecond)

	cancel()
	pf.Wait()
	pf2.Wait()
	<-bl.gcDone
	<-bl2.gcDone
}

func TestEngineSetConfigUpdatesPeerFilterRuleURLWithoutRebuild(t *testing.T) {
	engine := newTestEngine(t, filepath.Join(t.TempDir(), "torrent"))
	before := engine.client

	// Update with empty -> valid HTTPS URL won't rebuild client.
	restart, err := engine.SetConfig(Config{
		ListenPort:        0,
		PeerFilterRuleURL: "https://example.com/rules.txt",
	})
	require.NoError(t, err)
	assert.False(t, restart)
	assert.Same(t, before, engine.client, "updating PeerFilterRuleURL must not rebuild torrent client")

	engine.peerFilter.mu.RLock()
	gotURL := engine.peerFilter.ruleURL
	engine.peerFilter.mu.RUnlock()
	assert.Equal(t, "https://example.com/rules.txt", gotURL)
}

func TestPeerFilterSetRuleURLMidFetchRefetchesNewURL(t *testing.T) {
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.txt":
			close(firstStarted)
			<-releaseFirst
			_, _ = w.Write([]byte("peerid:-AA01\n"))
		case "/b.txt":
			_, _ = w.Write([]byte("peerid:-BB02\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pf := NewPeerFilter(ctx, nil, t.TempDir())
	pf.httpClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			cloned.URL.Scheme = "https"
			cloned.URL.Host = strings.TrimPrefix(srv.URL, "https://")
			return srv.Client().Transport.RoundTrip(cloned)
		}),
	}

	require.NoError(t, pf.SetRuleURL("https://rules.example.com/a.txt"))
	<-firstStarted

	// Switch to B while A is still in flight.
	require.NoError(t, pf.SetRuleURL("https://rules.example.com/b.txt"))
	close(releaseFirst)
	pf.fetchWg.Wait()

	_, matchA := pf.matchPeer([]byte("-AA01-12345678901234"), "")
	_, matchB := pf.matchPeer([]byte("-BB02-12345678901234"), "")
	assert.False(t, matchA, "stale A rules must not overwrite newer B target")
	assert.True(t, matchB, "B rules must be fetched after A finishes")

	cancel()
	pf.Wait()
}

func TestPeerFilterConcurrentSetRuleURLAndCloseNoRace(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("peerid:-ZZ01\n"))
	}))
	defer srv.Close()

	clean, err := ValidatePeerFilterRuleURL("  https://example.com/rules.txt  ")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/rules.txt", clean)
	cleanEmpty, err := ValidatePeerFilterRuleURL("   ")
	require.NoError(t, err)
	assert.Empty(t, cleanEmpty)

	for iter := 0; iter < 20; iter++ {
		pf := NewPeerFilter(context.Background(), nil, t.TempDir())
		pf.httpClient = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cloned := req.Clone(req.Context())
				cloned.URL.Scheme = "https"
				cloned.URL.Host = strings.TrimPrefix(srv.URL, "https://")
				return srv.Client().Transport.RoundTrip(cloned)
			}),
		}

		var wg sync.WaitGroup
		start := make(chan struct{})
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				for step := 0; step < 5; step++ {
					target := fmt.Sprintf("https://rules.example.com/list-%d-%d.txt", idx, step)
					if step%3 == 0 {
						target = ""
					}
					_ = pf.SetRuleURL(target)
				}
			}(g)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			pf.Close()
		}()
		close(start)
		wg.Wait()
		pf.Close()
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
