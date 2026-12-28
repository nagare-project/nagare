package torrentstream

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTorrentMetaInfoDownloadIsBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(strings.Repeat("x", maximumTorrentBytes+1)))
	}))
	defer server.Close()

	_, err := fetchTorrentMetaInfoWithClient(context.Background(), server.URL, server.Client())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "4 MiB")
}

func TestTorrentURLRejectsCredentialsAndPrivateAddresses(t *testing.T) {
	require.Error(t, validateTorrentURL("https://user:secret@example.com/release.torrent"))
	require.Error(t, validateTorrentURL("file:///tmp/release.torrent"))
	require.Error(t, validateTorrentURL("http://localhost/release.torrent"))
	require.Error(t, validateTorrentURL("http://metadata/release.torrent"))
	require.Error(t, validateTorrentURL("http://127.0.0.1/release.torrent"))
	require.Error(t, validateTorrentURL("http://0.1.2.3/release.torrent"))
	require.Error(t, validateTorrentURL("http://2130706433/release.torrent"))
	require.Error(t, validateTorrentURL("http://0x7f000001/release.torrent"))
	require.Error(t, validateTorrentURL("http://127.1/release.torrent"))
	require.Error(t, validateTorrentURL("http://[fe80::1%25en0]/release.torrent"))
	for _, raw := range []string{"0.1.2.3", "127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.0.1", "240.0.0.1", "255.255.255.255", "::1"} {
		assert.Truef(t, unsafeTorrentAddress(net.ParseIP(raw)), "%s 应被拦截", raw)
	}
}

func TestTorrentMetaInfoUsesProxyAndBlocksPrivateRedirect(t *testing.T) {
	var seenHost string
	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		if r.URL.Path == "/redirect-local" {
			http.Redirect(w, r, "http://127.0.0.1/secret.torrent", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-a-valid-bencode"))
	}))
	defer proxyServer.Close()

	proxyURL, err := url.Parse(proxyServer.URL)
	require.NoError(t, err)
	proxyFn := func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	_, err = fetchTorrentMetaInfoWithProxy(context.Background(), "http://tracker.example.test/a.torrent", proxyFn)
	require.Error(t, err)
	assert.Equal(t, "tracker.example.test", seenHost)
	assert.Contains(t, err.Error(), "种子文件内容无效")

	_, err = fetchTorrentMetaInfoWithProxy(context.Background(), "http://tracker.example.test/redirect-local", proxyFn)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "无法下载种子文件")

	credProxy, _ := url.Parse("http://alice:p@ssword@127.0.0.1:1")
	_, err = fetchTorrentMetaInfoWithProxy(context.Background(), "http://tracker.example.test/a.torrent",
		func(*http.Request) (*url.URL, error) { return credProxy, nil })
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "ssword")
	assert.NotContains(t, err.Error(), "alice")
}

func makeTestTorrentBytes(t *testing.T, name, announce string, private bool, pieceLength int64) (string, []byte) {
	t.Helper()
	info := metainfo.Info{
		Name:        name,
		PieceLength: pieceLength,
		Length:      1024,
		Pieces:      []byte{0x00, 0xff, 0xfe, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11},
	}
	if private {
		v := true
		info.Private = &v
	}
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi := metainfo.MetaInfo{
		Announce:  announce,
		InfoBytes: infoBytes,
	}
	var buf bytes.Buffer
	require.NoError(t, mi.Write(&buf))
	return strings.ToLower(mi.HashInfoBytes().HexString()), buf.Bytes()
}

func TestFetchPublicTorrentBytesMergesDedupedTrackersAndRejectsPrivate(t *testing.T) {
	wantHash, pubBytes := makeTestTorrentBytes(t, "Sample Anime", "http://orig.example.test/announce", false, 16384)
	_, privBytes := makeTestTorrentBytes(t, "Private Anime", "http://pt.example.test/announce?passkey=secret", true, 16384)
	_, badPieceBytes := makeTestTorrentBytes(t, "Bad Piece", "http://orig.example.test/announce", false, 0)

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		switch r.URL.Path {
		case "/public.torrent":
			_, _ = w.Write(pubBytes)
		case "/private.torrent":
			_, _ = w.Write(privBytes)
		case "/badpiece.torrent":
			_, _ = w.Write(badPieceBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer proxyServer.Close()

	proxyURL, err := url.Parse(proxyServer.URL)
	require.NoError(t, err)
	proxyFn := func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	extra := []string{
		"http://orig.example.test/announce",
		"udp://tracker1.example.test:1337/announce",
		"udp://tracker1.example.test:1337/announce",
		"file:///etc/passwd",
		"https://tracker2.example.test/announce",
	}
	gotHash, gotBytes, gotName, err := fetchPublicTorrentBytesWithProxy(context.Background(), "http://tracker.example.test/public.torrent", proxyFn, extra)
	require.NoError(t, err)
	assert.Equal(t, wantHash, gotHash)
	assert.Equal(t, "Sample Anime", gotName)

	parsed, err := metainfo.Load(bytes.NewReader(gotBytes))
	require.NoError(t, err)
	assert.Equal(t, wantHash, strings.ToLower(parsed.HashInfoBytes().HexString()))
	assert.Equal(t, metainfo.AnnounceList{
		{"http://orig.example.test/announce"},
		{"udp://tracker1.example.test:1337/announce"},
		{"https://tracker2.example.test/announce"},
	}, parsed.AnnounceList)

	// Private torrent must be rejected.
	_, _, _, err = fetchPublicTorrentBytesWithProxy(context.Background(), "http://tracker.example.test/private.torrent", proxyFn, extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "私有")

	// Zero piece length must be rejected.
	_, _, _, err = fetchPublicTorrentBytesWithProxy(context.Background(), "http://tracker.example.test/badpiece.torrent", proxyFn, extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "种子文件内容无效")
}

func TestAppendTrackersToMagnet(t *testing.T) {
	base := "magnet:?dn=Test&tr=udp%3A%2F%2Forig.example%3A1337%2Fannounce&xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	out := AppendTrackersToMagnet(base, []string{
		"udp://orig.example:1337/announce",
		"udp://extra.example:6969/announce",
		"udp://extra.example:6969/announce",
		"javascript:alert(1)",
	})
	u, err := url.Parse(out)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"udp://orig.example:1337/announce",
		"udp://extra.example:6969/announce",
	}, u.Query()["tr"])

	assert.Equal(t, "http://example.com/a.torrent", AppendTrackersToMagnet("http://example.com/a.torrent", []string{"udp://extra.example:6969/announce"}))
	assert.Equal(t, base, AppendTrackersToMagnet(base, []string{"udp://orig.example:1337/announce"}))
	// Reject loopback/private tracker URLs and preserve existing parameter order (dn before xt).
	outSafe := AppendTrackersToMagnet(base, []string{
		"http://127.0.0.1:8080/announce",
		"http://localhost/announce",
		"udp://user:pass@tracker.example:1337/announce",
		"udp://public.example:6969/announce",
	})
	assert.True(t, strings.HasPrefix(outSafe, base+"&tr="), "must preserve original parameter order/encoding: %s", outSafe)
	assert.NotContains(t, outSafe, "127.0.0.1")
	assert.NotContains(t, outSafe, "localhost")
	assert.NotContains(t, outSafe, "user")
	assert.Contains(t, outSafe, url.QueryEscape("udp://public.example:6969/announce"))
}

func TestMergeTorrentExtraTrackersHandlesEmptyAndUnsafeAnnounceList(t *testing.T) {
	info := metainfo.Info{
		Name:        "EdgeAnime",
		PieceLength: 16384,
		Length:      1024,
		Pieces:      bytes.Repeat([]byte{0x01}, 20),
	}
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	wantHash := strings.ToLower((&metainfo.MetaInfo{InfoBytes: infoBytes}).HashInfoBytes().HexString())

	// Case 1: announce-list contains only empty/whitespace entries -> must keep meta.Announce.
	miEmptyList := metainfo.MetaInfo{
		Announce:     "http://orig.example.test/announce",
		AnnounceList: metainfo.AnnounceList{{}, {"   "}},
		InfoBytes:    infoBytes,
		UrlList:      []string{"http://webseed.example.test/file"},
	}
	var buf1 bytes.Buffer
	require.NoError(t, miEmptyList.Write(&buf1))
	got1, err := mergeTorrentExtraTrackers(&miEmptyList, buf1.Bytes(), []string{
		"udp://extra.example.test:1337/announce",
		"http://127.0.0.1/announce",
	})
	require.NoError(t, err)
	parsed1, err := metainfo.Load(bytes.NewReader(got1))
	require.NoError(t, err)
	assert.Equal(t, wantHash, strings.ToLower(parsed1.HashInfoBytes().HexString()))
	assert.Empty(t, parsed1.UrlList)
	assert.Equal(t, metainfo.AnnounceList{
		{"http://orig.example.test/announce"},
		{"udp://extra.example.test:1337/announce"},
	}, parsed1.AnnounceList)

	// Case 2: effective announce-list excludes meta.Announce -> must not dedup extra tracker against ignored meta.Announce.
	miOverride := metainfo.MetaInfo{
		Announce:     "http://shadowed.example.test/announce",
		AnnounceList: metainfo.AnnounceList{{"http://127.0.0.1:9999/bad"}, {"http://active.example.test/announce"}},
		InfoBytes:    infoBytes,
	}
	var buf2 bytes.Buffer
	require.NoError(t, miOverride.Write(&buf2))
	got2, err := mergeTorrentExtraTrackers(&miOverride, buf2.Bytes(), []string{"http://shadowed.example.test/announce"})
	require.NoError(t, err)
	parsed2, err := metainfo.Load(bytes.NewReader(got2))
	require.NoError(t, err)
	assert.Equal(t, metainfo.AnnounceList{
		{"http://active.example.test/announce"},
		{"http://shadowed.example.test/announce"},
	}, parsed2.AnnounceList)
}
