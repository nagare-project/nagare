//go:build darwin && cgo && !ios

package tray

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stubPickDirHooks(t *testing.T, open func(uint64, string, string), cancel func(uint64), cancelAll func()) {
	t.Helper()
	pickDirMu.Lock()
	origOpen := pickDirOpenFn
	origCancel := pickDirCancelFn
	origCancelAll := pickDirCancelAllFn
	origRunning := pickDirLoopRunning
	pickDirOpenFn = open
	if cancel != nil {
		pickDirCancelFn = cancel
	} else {
		pickDirCancelFn = func(uint64) {}
	}
	if cancelAll != nil {
		pickDirCancelAllFn = cancelAll
	} else {
		pickDirCancelAllFn = func() {}
	}
	pickDirMu.Unlock()

	t.Cleanup(func() {
		pickDirMu.Lock()
		pickDirLoopRunning = origRunning
		pickDirOpenFn = origOpen
		pickDirCancelFn = origCancel
		pickDirCancelAllFn = origCancelAll
		clear(pickDirWaiters)
		pickDirMu.Unlock()
	})
}

func TestPickDirDarwinSelectionAndNormalization(t *testing.T) {
	t.Run("正常选目录并裁掉末尾斜杠", func(t *testing.T) {
		var gotPrompt, gotInit string
		stubPickDirHooks(t, func(token uint64, prompt, initialDir string) {
			gotPrompt = prompt
			gotInit = initialDir
			go completePickDir(token, "/Volumes/Samsung_T5/anime///", false, true)
		}, nil, nil)
		setPickDirLoopRunning(true)

		path, cancelled, ok, err := PickDir(context.Background(), "选择目录", "/Volumes/Samsung_T5")
		require.NoError(t, err)
		assert.True(t, ok)
		assert.False(t, cancelled)
		assert.Equal(t, "/Volumes/Samsung_T5/anime", path)
		assert.Equal(t, "选择目录", gotPrompt)
		assert.Equal(t, "/Volumes/Samsung_T5", gotInit)
	})

	t.Run("根目录保留单个斜杠", func(t *testing.T) {
		stubPickDirHooks(t, func(token uint64, _, _ string) {
			go completePickDir(token, "/", false, true)
		}, nil, nil)
		setPickDirLoopRunning(true)

		path, cancelled, ok, err := PickDir(context.Background(), "", "")
		require.NoError(t, err)
		assert.True(t, ok)
		assert.False(t, cancelled)
		assert.Equal(t, "/", path)
	})

	t.Run("空路径自动归一为 cancelled", func(t *testing.T) {
		stubPickDirHooks(t, func(token uint64, _, _ string) {
			go completePickDir(token, "", false, true)
		}, nil, nil)
		setPickDirLoopRunning(true)

		path, cancelled, ok, err := PickDir(context.Background(), "", "")
		require.NoError(t, err)
		assert.True(t, ok)
		assert.True(t, cancelled)
		assert.Empty(t, path)
	})

	t.Run("主线程上报 NSApp 未运行时回退 ok=false", func(t *testing.T) {
		stubPickDirHooks(t, func(token uint64, _, _ string) {
			go completePickDir(token, "", false, false)
		}, nil, nil)
		setPickDirLoopRunning(true)

		path, cancelled, ok, err := PickDir(context.Background(), "", "")
		require.NoError(t, err)
		assert.False(t, ok)
		assert.False(t, cancelled)
		assert.Empty(t, path)
	})
}

func TestPickDirDarwinContextCancelCleansWaiter(t *testing.T) {
	opened := make(chan uint64, 1)
	cancelledToken := make(chan uint64, 1)
	stubPickDirHooks(t,
		func(token uint64, _, _ string) { opened <- token },
		func(token uint64) { cancelledToken <- token },
		nil,
	)
	setPickDirLoopRunning(true)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, ok, err := PickDir(ctx, "选择目录", "")
		assert.True(t, ok)
		done <- err
	}()

	tok := <-opened
	cancel()

	require.ErrorIs(t, <-done, context.Canceled)
	assert.Equal(t, tok, <-cancelledToken)

	pickDirMu.Lock()
	_, exists := pickDirWaiters[tok]
	pickDirMu.Unlock()
	assert.False(t, exists, "取消后不应残留 waiter")

	// 延迟到达的旧回调应安全忽略
	completePickDir(tok, "/tmp/late", false, true)
}

func TestPickDirDarwinLoopShutdownUnblocksInFlightWaiter(t *testing.T) {
	opened := make(chan uint64, 1)
	var cancelAllCalls atomic.Int32
	stubPickDirHooks(t,
		func(token uint64, _, _ string) { opened <- token },
		nil,
		func() { cancelAllCalls.Add(1) },
	)
	setPickDirLoopRunning(true)

	type result struct {
		path      string
		cancelled bool
		ok        bool
		err       error
	}
	resCh := make(chan result, 1)
	go func() {
		p, c, ok, err := PickDir(context.Background(), "选择目录", "")
		resCh <- result{p, c, ok, err}
	}()

	<-opened
	setPickDirLoopRunning(false)

	select {
	case res := <-resCh:
		require.NoError(t, res.err)
		assert.True(t, res.ok, "退出中断已在途弹窗应返回 cancelled 而非再起 osascript")
		assert.True(t, res.cancelled)
		assert.Empty(t, res.path)
	case <-time.After(2 * time.Second):
		t.Fatal("主循环退出未唤醒在途 PickDir")
	}
	assert.Equal(t, int32(1), cancelAllCalls.Load())

	// 退出后的新请求应直接返回 ok=false
	_, _, ok, err := PickDir(context.Background(), "选择目录", "")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestPickDirDarwinShutdownDuringOpenIssuesTargetedCancel(t *testing.T) {
	enterOpen := make(chan struct{})
	releaseOpen := make(chan struct{})
	var cancelTokens []uint64
	var mu sync.Mutex

	stubPickDirHooks(t,
		func(token uint64, _, _ string) {
			close(enterOpen)
			<-releaseOpen
		},
		func(token uint64) {
			mu.Lock()
			cancelTokens = append(cancelTokens, token)
			mu.Unlock()
		},
		nil,
	)
	setPickDirLoopRunning(true)

	done := make(chan bool, 1)
	go func() {
		_, cancelled, ok, err := PickDir(context.Background(), "选择目录", "")
		assert.NoError(t, err)
		assert.True(t, ok)
		assert.True(t, cancelled)
		done <- true
	}()

	<-enterOpen
	// 精确卡在 openFn 返回前把循环关掉
	setPickDirLoopRunning(false)
	close(releaseOpen)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PickDir 未在并发退出时及时返回")
	}

	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, cancelTokens, 1, "应针对该 token 补发取消，防止孤立面板")
}
