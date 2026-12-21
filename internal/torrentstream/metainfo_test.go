package torrentstream

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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
