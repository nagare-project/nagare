// 客户端通用行为：网络失败分类、响应体限读、UA 缺省、BaseURL 归一化、错误类型。
package animego_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/animego"
)

// closedPortURL 拿一个刚释放的本地端口 —— 连接必被拒绝。
func closedPortURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return "http://" + addr
}

func TestNetworkRefusedIsUnavailable(t *testing.T) {
	// 决议 CQ3 的失败模式表：「API 不可达 → 本地库全功能，弹幕标为不可用」。
	// 前提就是调用方能从错误里认出「不可达」—— 公开与鉴权端点都要覆盖。
	c := animego.New(animego.Options{ListRequestInterval: -1, RetryBackoff: -1, BaseURL: closedPortURL(t)})
	c.RestoreSession(animego.Session{AccessToken: "at", RefreshCookie: "rt"})
	ctx := context.Background()

	_, err := c.Comments(ctx, 184300007)
	assertKind(t, err, animego.ErrUnavailable)

	_, err = c.Match(ctx, animego.MatchInput{FileName: "f.mkv", Episode: 1})
	assertKind(t, err, animego.ErrUnavailable)

	assertKind(t, c.EnsureSubscription(ctx, 1), animego.ErrUnavailable)
}

func TestResponseBodyLimit(t *testing.T) {
	// 超过 8MB 的响应按形状异常拒收，防止异常服务端炸内存。
	huge := strings.Repeat("a", 8<<20+16)
	c := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, huge)
	})

	_, err := c.Comments(context.Background(), 184300007)
	ae := assertKind(t, err, animego.ErrDecode)
	assert.Contains(t, ae.Error(), "上限")
}

func TestDefaultUserAgent(t *testing.T) {
	rec := &recorder{}
	url := newRecordingServer(t, rec, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `{"count":0,"comments":[]}`)
	})

	// 不注入 UserAgent：应回落到兜底 UA。
	c := animego.New(animego.Options{ListRequestInterval: -1, BaseURL: url})
	_, err := c.Comments(context.Background(), 1)
	require.NoError(t, err)

	reqs := rec.all()
	require.Len(t, reqs, 1)
	assert.Equal(t, "nagare/dev", reqs[0].UA, "未注入版本时用兜底 UA")
}

func TestTrailingSlashBaseURL(t *testing.T) {
	rec := &recorder{}
	url := newRecordingServer(t, rec, func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, `{"count":0,"comments":[]}`)
	})

	c := animego.New(animego.Options{ListRequestInterval: -1, BaseURL: url + "/", UserAgent: "nagare/test"})
	_, err := c.Comments(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, "/api/dandanplay/comments/1", rec.all()[0].Path, "末尾斜杠不该产生双斜杠路径")
}

func TestErrorTypeBehavior(t *testing.T) {
	underlying := errors.New("connection refused")
	err := &animego.Error{Kind: animego.ErrUnavailable, Op: "comments", Err: underlying}

	// errors.As / Unwrap 链路完整。
	var ae *animego.Error
	require.ErrorAs(t, error(err), &ae)
	assert.Equal(t, animego.ErrUnavailable, ae.Kind)
	assert.ErrorIs(t, err, underlying)

	// 中文信息含操作名、恢复动作与底层原因 —— 错误必须可行动。
	msg := err.Error()
	assert.Contains(t, msg, "comments")
	assert.Contains(t, msg, "本地播放不受影响")
	assert.Contains(t, msg, "connection refused")

	// 各分类都有恢复提示，且 String() 可读（日志/测试输出用）。
	kinds := map[animego.ErrKind]string{
		animego.ErrUnavailable: "unavailable",
		animego.ErrAuthExpired: "auth-expired",
		animego.ErrRateLimited: "rate-limited",
		animego.ErrBadRequest:  "bad-request",
		animego.ErrDecode:      "decode",
	}
	for kind, str := range kinds {
		assert.Equal(t, str, kind.String())
		e := &animego.Error{Kind: kind, Op: "op"}
		assert.NotEmpty(t, e.Error())
		assert.NotContains(t, e.Error(), "未知错误")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestIdempotentRetriesTransientNetworkErrorAndReplaysBody(t *testing.T) {
	var attempts atomic.Int32
	var seenBodies []string

	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				seenBodies = append(seenBodies, string(body))
				if attempts.Add(1) == 1 {
					return nil, &url.Error{Op: "Post", URL: r.URL.String(), Err: errors.New("TLS handshake timeout")}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"matched":true,"source":"dandanplay","anime":{"anilistId":1},"episodeMap":{"1":{"dandanEpisodeId":1001,"title":"第1话"}}}`)),
				}, nil
			}),
		},
	})

	res, err := c.Match(context.Background(), animego.MatchInput{
		FileName: "show-01.mkv",
		FileHash: "abc123",
		FileSize: 1024,
		Episode:  1,
		Keyword:  "测试番",
	})
	require.NoError(t, err)
	assert.True(t, res.Matched)
	assert.Equal(t, int32(2), attempts.Load())
	require.Len(t, seenBodies, 2)
	assert.Equal(t, seenBodies[0], seenBodies[1], "POST 重试必须原样重放请求体")

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(seenBodies[1]), &payload))
	assert.Equal(t, "show-01.mkv", payload["fileName"])
}

func TestIdempotentRetriesGatewayStatusAndCapsAtTwoAttempts(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var attempts atomic.Int32
			c := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) == 1 {
					respond(w, status, `{"error":"edge timeout"}`)
					return
				}
				respond(w, http.StatusOK, `{"count":1,"comments":[{"cid":1,"p":"1,1,16777215","m":"hi"}]}`)
			})

			cs, err := c.Comments(context.Background(), 42)
			require.NoError(t, err)
			require.Len(t, cs, 1)
			assert.Equal(t, int32(2), attempts.Load())
		})
	}

	var attempts atomic.Int32
	c := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		respond(w, http.StatusBadGateway, `{"error":"still down"}`)
	})
	_, err := c.Comments(context.Background(), 42)
	ae := assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, http.StatusBadGateway, ae.Status)
	assert.Equal(t, int32(2), attempts.Load(), "连续失败最多尝试两次")
}

func TestIdempotentDoesNotRetryRateLimitClientErrorsOr500(t *testing.T) {
	cases := []struct {
		name   string
		status int
		kind   animego.ErrKind
	}{
		{"429", http.StatusTooManyRequests, animego.ErrRateLimited},
		{"400", http.StatusBadRequest, animego.ErrBadRequest},
		{"404", http.StatusNotFound, animego.ErrBadRequest},
		{"500", http.StatusInternalServerError, animego.ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			c := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				respond(w, tc.status, `{"error":"boom"}`)
			})
			_, err := c.Comments(context.Background(), 42)
			assertKind(t, err, tc.kind)
			assert.Equal(t, int32(1), attempts.Load(), "状态码 %d 不应重试", tc.status)
		})
	}
}

func TestIdempotentStopsRetryWhenContextCanceledDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	entered := make(chan struct{}, 1)
	var attempts atomic.Int32

	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        5 * time.Second,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				attempts.Add(1)
				entered <- struct{}{}
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"edge busy"}`)),
				}, nil
			}),
		},
	})

	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := c.Comments(ctx, 42)
		done <- err
	}()

	<-entered
	cancel()

	err := <-done
	assertKind(t, err, animego.ErrUnavailable)
	assert.ErrorIs(t, err, context.Canceled, "退避期间取消应返回 context.Canceled，而非把首轮 503 暴露给上层")
	assert.Equal(t, int32(1), attempts.Load(), "退避期间 ctx 取消不应发起第二次请求")
	assert.Less(t, time.Since(start), time.Second, "取消应立即返回，不等完整退避")
}

func TestDefaultTransportConfig(t *testing.T) {
	tr := animego.DefaultTransportForTest()
	assert.False(t, tr.ForceAttemptHTTP2, "必须关闭 HTTP/2 尝试，固定使用 HTTP/1.1")
	assert.NotNil(t, tr.TLSNextProto)
	assert.Empty(t, tr.TLSNextProto)
	assert.Equal(t, 30*time.Second, tr.IdleConnTimeout)
	assert.Equal(t, 15*time.Second, tr.ResponseHeaderTimeout)
	assert.Equal(t, 15*time.Second, tr.TLSHandshakeTimeout)
}

func TestIdempotentDoesNotRetryClientTimeoutOrDeadlineExceeded(t *testing.T) {
	t.Run("Client.Timeout", func(t *testing.T) {
		var attempts atomic.Int32
		release := make(chan struct{})
		defer close(release)

		url := newRecordingServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		c := animego.New(animego.Options{
			ListRequestInterval: -1,
			RetryBackoff:        -1,
			BaseURL:             url,
			HTTPClient:          &http.Client{Timeout: 80 * time.Millisecond},
		})

		_, err := c.Comments(context.Background(), 42)
		assertKind(t, err, animego.ErrUnavailable)
		assert.Equal(t, int32(1), attempts.Load(), "整请求 Client.Timeout 到期不应再重试")
	})

	t.Run("context.DeadlineExceeded", func(t *testing.T) {
		assert.False(t, animego.IsRetryableTransportErrorForTest(context.DeadlineExceeded))
		assert.False(t, animego.IsRetryableTransportErrorForTest(&url.Error{
			Op:  "Get",
			URL: "https://example.invalid",
			Err: context.DeadlineExceeded,
		}))

		var attempts atomic.Int32
		c := animego.New(animego.Options{
			ListRequestInterval: -1,
			RetryBackoff:        -1,
			BaseURL:             "https://example.invalid",
			HTTPClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					attempts.Add(1)
					return nil, &url.Error{Op: "Get", URL: r.URL.String(), Err: context.DeadlineExceeded}
				}),
			},
		})

		_, err := c.Comments(context.Background(), 42)
		assertKind(t, err, animego.ErrUnavailable)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, int32(1), attempts.Load(), "context.DeadlineExceeded 不应重试")
	})
}

func TestIdempotentRetriesResponseHeaderTimeoutClosesIdleConnectionsAndSucceeds(t *testing.T) {
	assert.True(t, animego.IsRetryableTransportErrorForTest(&url.Error{
		Op:  "Post",
		URL: "https://example.invalid",
		Err: errors.New("net/http: timeout awaiting response headers"),
	}))

	var (
		fastActive atomic.Int32
		matchCalls atomic.Int32
	)
	bothFastActive := make(chan struct{})
	releaseFast := make(chan struct{})
	attempt1Aborted := make(chan struct{})
	testDone := make(chan struct{})
	defer close(testDone)

	var (
		connMu       sync.Mutex
		initialAddrs = map[string]bool{}
		idleAddrs    = map[string]bool{}
		closedAddrs  = map[string]bool{}
	)
	bothIdle := make(chan struct{})
	var bothIdleOnce sync.Once
	bothClosed := make(chan struct{})
	var bothClosedOnce sync.Once

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/dandanplay/comments/") {
			connMu.Lock()
			initialAddrs[r.RemoteAddr] = true
			connMu.Unlock()
			if fastActive.Add(1) == 2 {
				close(bothFastActive)
			}
			<-releaseFast
			respond(w, http.StatusOK, `{"count":0,"comments":[]}`)
			return
		}

		_, _ = io.Copy(io.Discard, r.Body)
		n := matchCalls.Add(1)
		if n == 1 {
			select {
			case <-r.Context().Done():
			case <-testDone:
			}
			close(attempt1Aborted)
			return
		}
		select {
		case <-attempt1Aborted:
		case <-testDone:
			return
		}
		connMu.Lock()
		wasInitial := initialAddrs[r.RemoteAddr]
		connMu.Unlock()
		assert.False(t, wasInitial, "关闭空闲连接后，二次重试必须新建连接而非复用旧连接")
		respond(w, http.StatusOK, `{"matched":true,"source":"dandanplay","anime":{"anilistId":1},"episodeMap":{"1":{"dandanEpisodeId":1001,"title":"第1话"}}}`)
	}))
	srv.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		addr := conn.RemoteAddr().String()
		connMu.Lock()
		defer connMu.Unlock()
		switch state {
		case http.StateIdle:
			if initialAddrs[addr] {
				idleAddrs[addr] = true
				if len(idleAddrs) == 2 {
					bothIdleOnce.Do(func() { close(bothIdle) })
				}
			}
		case http.StateClosed, http.StateHijacked:
			if initialAddrs[addr] {
				closedAddrs[addr] = true
				if len(closedAddrs) == 2 {
					bothClosedOnce.Do(func() { close(bothClosed) })
				}
			}
		}
	}
	srv.Start()
	defer srv.Close()

	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             srv.URL,
	})
	c.SetOwnedResponseHeaderTimeoutForTest(40 * time.Millisecond)

	// 先并发预热两条连接，确保连接池内存在处于 StateIdle 的空闲连接。
	fastErrs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func(id int) {
			_, err := c.Comments(context.Background(), int64(id+1))
			fastErrs <- err
		}(i)
	}
	<-bothFastActive
	close(releaseFast)
	require.NoError(t, <-fastErrs)
	require.NoError(t, <-fastErrs)
	select {
	case <-bothIdle:
	case <-time.After(2 * time.Second):
		t.Fatal("等待预热连接进入空闲池超时")
	}

	// 首次 Match 触发 ResponseHeaderTimeout，清理空闲连接并在第二次尝试新建连接成功。
	res, err := c.Match(context.Background(), animego.MatchInput{FileName: "a.mkv", Episode: 1})
	require.NoError(t, err)
	assert.True(t, res.Matched)
	assert.Equal(t, int32(2), matchCalls.Load())

	select {
	case <-bothClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("首次 ResponseHeaderTimeout 重试前应关闭池内全部旧空闲连接")
	}
}

func TestIdempotentResponseHeaderTimeoutCapsAtTwoAttempts(t *testing.T) {
	var attempts atomic.Int32
	testDone := make(chan struct{})
	defer close(testDone)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		select {
		case <-r.Context().Done():
		case <-testDone:
		}
	}))
	defer srv.Close()

	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             srv.URL,
	})
	c.SetOwnedResponseHeaderTimeoutForTest(40 * time.Millisecond)

	_, err := c.Comments(context.Background(), 42)
	assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, int32(2), attempts.Load(), "ResponseHeaderTimeout 最多重试一次（共两次尝试）")
}

func TestIdempotentSkipsRetryWhenRemainingBudgetTooSmall(t *testing.T) {
	var attempts atomic.Int32
	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				attempts.Add(1)
				return nil, errors.New("temporary dial failure")
			}),
		},
	})

	// 剩余预算小于 minRetryBudget（1s）：直接返回，不拿极短预算发起必然超时的二次请求。
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	_, err := c.Comments(ctx, 42)
	assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, int32(1), attempts.Load())
}

func TestIdempotentStopsRetryWhenContextCanceledDuringRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var attempts atomic.Int32

	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				attempts.Add(1)
				cancel()
				return nil, ctx.Err()
			}),
		},
	})

	_, err := c.Comments(ctx, 42)
	assertKind(t, err, animego.ErrUnavailable)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, int32(1), attempts.Load())
}

type failingReadCloser struct{ err error }

func (f failingReadCloser) Read([]byte) (int, error) { return 0, f.err }
func (f failingReadCloser) Close() error             { return nil }

func TestIdempotentRetriesBodyReadError(t *testing.T) {
	var attempts atomic.Int32
	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if attempts.Add(1) == 1 {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       failingReadCloser{err: io.ErrUnexpectedEOF},
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"count":0,"comments":[]}`)),
				}, nil
			}),
		},
	})

	cs, err := c.Comments(context.Background(), 42)
	require.NoError(t, err)
	assert.Empty(t, cs)
	assert.Equal(t, int32(2), attempts.Load())
}

func TestAuthAndWriteEndpointsNeverRetry(t *testing.T) {
	var loginAttempts atomic.Int32
	cLogin := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		loginAttempts.Add(1)
		respond(w, http.StatusServiceUnavailable, `{"error":"busy"}`)
	})
	_, err := cLogin.Login(context.Background(), "u@example.com", "pw")
	assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, int32(1), loginAttempts.Load(), "登录端点绝不重试")

	var subAttempts atomic.Int32
	cSub := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		subAttempts.Add(1)
		respond(w, http.StatusServiceUnavailable, `{"error":"busy"}`)
	})
	cSub.RestoreSession(animego.Session{AccessToken: "at"})
	err = cSub.EnsureSubscription(context.Background(), 123)
	assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, int32(1), subAttempts.Load(), "订阅写端点绝不重试")

	var markAttempts atomic.Int32
	cMark := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				markAttempts.Add(1)
				return nil, errors.New("connection reset by peer")
			}),
		},
	})
	cMark.RestoreSession(animego.Session{AccessToken: "at"})
	err = cMark.MarkWatched(context.Background(), 123, 1)
	assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, int32(1), markAttempts.Load(), "进度回写端点遇网络错误也绝不重试")

	var refreshAttempts atomic.Int32
	cRefresh := newTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/auth/refresh" {
			refreshAttempts.Add(1)
			respond(w, http.StatusServiceUnavailable, `{"error":"busy"}`)
			return
		}
		respond(w, http.StatusUnauthorized, `{"error":{"code":"UNAUTHORIZED"}}`)
	})
	cRefresh.RestoreSession(animego.Session{AccessToken: "expired", RefreshCookie: "rt"})
	err = cRefresh.MarkWatched(context.Background(), 123, 1)
	assertKind(t, err, animego.ErrUnavailable)
	assert.Equal(t, int32(1), refreshAttempts.Load(), "刷新端点绝不重试")
}

func TestCloseIdleConnectionsSafeOnOwnedAndCustomClient(t *testing.T) {
	cDefault := animego.New(animego.Options{ListRequestInterval: -1, RetryBackoff: -1})
	cDefault.CloseIdleConnections()

	cCustom := animego.New(animego.Options{ListRequestInterval: -1, RetryBackoff: -1, HTTPClient: &http.Client{}})
	cCustom.CloseIdleConnections()
}

func TestTransportErrorRedactsProxyCredentials(t *testing.T) {
	c := animego.New(animego.Options{
		ListRequestInterval: -1,
		RetryBackoff:        -1,
		BaseURL:             "https://example.invalid",
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, &url.Error{
					Op:  "Get",
					URL: r.URL.String(),
					Err: errors.New("proxyconnect tcp: dial tcp http://alice:supersecret@127.0.0.1:7890: connection refused"),
				}
			}),
		},
	})

	_, err := c.Comments(context.Background(), 42)
	ae := assertKind(t, err, animego.ErrUnavailable)
	assert.NotContains(t, ae.Error(), "supersecret")
	assert.NotContains(t, ae.Error(), "alice")
	assert.Contains(t, ae.Error(), "<redacted>@")
}
