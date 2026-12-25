//go:build !android && !ios

package rqbit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func seekTestHandler(t *testing.T, upstream string, id int, infohash string) http.Handler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	api := newAPIClient()
	t.Cleanup(api.closeIdle)
	b := &Backend{api: api, sess: &session{
		ctx: ctx, hasTorrent: true, baseURL: upstream, torrentID: id, infohash: infohash,
		trace: playbackTrace{started: time.Now()},
	}}
	return b.Handler()
}

func TestSeekProxyForwardsHEAD(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 63-63/64")
		w.Header().Set("Content-Length", "1")
		if r.Method != http.MethodHead || r.Header.Get("Range") != "bytes=63-63" || r.Header.Get("X-Nagare-Stream-Role") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
	}))
	t.Cleanup(upstream.Close)
	handler := seekTestHandler(t, upstream.URL, 0, testInfohash)
	req := httptest.NewRequest(http.MethodHead, "/t/"+testInfohash+"/0", nil)
	req.Header.Set("Range", "bytes=63-63")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	require.Equal(t, http.StatusPartialContent, response.Code, "HEAD must reach the sidecar as a HEAD request")
	require.Equal(t, "bytes 63-63/64", response.Header().Get("Content-Range"))
	require.Equal(t, "1", response.Header().Get("Content-Length"))
	require.Empty(t, response.Body.Bytes())
}

func TestSidecarSeparatesPlaybackAndAuxiliaryReads(t *testing.T) {
	const roleHeader = "X-Nagare-Stream-Role"
	roles := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		roles <- r.Header.Get(roleHeader)
		w.WriteHeader(http.StatusPartialContent)
	}))
	t.Cleanup(upstream.Close)

	handler := seekTestHandler(t, upstream.URL, 0, testInfohash).(streamHandler)
	handler.backend.sess.retired = &retiredFile{index: 1}
	req := httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/0", nil)
	req.Header.Set("Range", "bytes=512-")
	req.Header.Set(roleHeader, "auxiliary")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	require.Equal(t, http.StatusPartialContent, response.Code)
	require.Equal(t, "playback", <-roles)

	req = httptest.NewRequest(http.MethodGet, "/t/"+testInfohash+"/1", nil)
	req.Header.Set("Range", "bytes=512-")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	require.Equal(t, http.StatusPartialContent, response.Code)
	require.Equal(t, "auxiliary", <-roles, "retired file cannot take playback priority")

	api := newAPIClient()
	t.Cleanup(api.closeIdle)
	resp, err := api.OpenStream(t.Context(), upstream.URL, 0, 0, "bytes=0-63")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, "auxiliary", <-roles)

	resp, err = api.OpenStartupStream(t.Context(), upstream.URL, 0, 0, "bytes=0-63")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, "startup", <-roles)
}

func TestSeekProxyDisconnectReleasesOnlyItsRange(t *testing.T) {
	type heldRange struct {
		serve chan struct{}
		done  chan struct{}
	}
	const oldRange = "bytes=0-"
	ranges := map[string]heldRange{}
	for _, value := range []string{oldRange, "bytes=1048576-", "bytes=0-15", "bytes=33554416-33554431"} {
		ranges[value] = heldRange{serve: make(chan struct{}), done: make(chan struct{})}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		held, ok := ranges[r.Header.Get("Range")]
		if !ok {
			http.Error(w, "unexpected Range", http.StatusBadRequest)
			return
		}
		defer close(held.done)
		w.Header().Set("Content-Length", "1")
		w.WriteHeader(http.StatusPartialContent)
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-held.serve:
			_, _ = io.WriteString(w, "x")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	proxy := httptest.NewServer(seekTestHandler(t, upstream.URL, 0, testInfohash))
	t.Cleanup(proxy.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	openRange := func(ctx context.Context, value string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/t/"+testInfohash+"/0", nil)
		require.NoError(t, err)
		req.Header.Set("Range", value)
		resp, err := proxy.Client().Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { _ = resp.Body.Close() })
		require.Equal(t, http.StatusPartialContent, resp.StatusCode)
		return resp
	}
	old := openRange(ctx, oldRange)
	responses := map[string]*http.Response{}
	for _, value := range []string{"bytes=0-15", "bytes=33554416-33554431", "bytes=1048576-"} {
		responses[value] = openRange(ctx, value)
	}
	select {
	case <-ranges[oldRange].done:
		t.Fatal("a new Range closed the still-connected old reader")
	default:
	}

	require.NoError(t, old.Body.Close())
	select {
	case <-ranges[oldRange].done:
	case <-ctx.Done():
		t.Fatal("the sidecar kept the old Range after its downstream connection closed")
	}
	for value, response := range responses {
		close(ranges[value].serve)
		body, err := io.ReadAll(response.Body)
		require.NoError(t, err, value)
		require.Equal(t, "x", string(body), value)
	}
}
