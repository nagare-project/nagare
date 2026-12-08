//go:build darwin && cgo && libmpv

package desktop

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withPromptHooks(t *testing.T, run func(uint64, string, string, string) (string, bool), cancel func(uint64), focus func()) {
	t.Helper()
	origRun, origCancel, origFocus := promptRunFn, promptCancelFn, promptFocusFn
	if run != nil {
		promptRunFn = run
	}
	if cancel != nil {
		promptCancelFn = cancel
	}
	if focus != nil {
		promptFocusFn = focus
	}
	t.Cleanup(func() {
		promptRunFn = origRun
		promptCancelFn = origCancel
		promptFocusFn = origFocus
	})
}

func TestDarwinPromptSupportsPrompt(t *testing.T) {
	assert.True(t, SupportsPrompt())
}

func TestDarwinPromptPreCancelledContext(t *testing.T) {
	var called atomic.Bool
	withPromptHooks(t,
		func(uint64, string, string, string) (string, bool) {
			called.Store(true)
			return "ignored", true
		},
		func(uint64) {},
		func() {},
	)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	text, ok := PromptText(ctx, "搜其他番", "输入番剧名", "")
	assert.False(t, ok)
	assert.Empty(t, text)
	assert.False(t, called.Load())
}

func TestDarwinPromptTrimsWhitespaceAndHandlesCancel(t *testing.T) {
	withPromptHooks(t,
		func(_ uint64, title, placeholder, initial string) (string, bool) {
			assert.Equal(t, "搜其他番", title)
			assert.Equal(t, "输入番剧名", placeholder)
			assert.Equal(t, "芙莉莲", initial)
			return "  \t 葬送的芙莉莲 \n ", true
		},
		func(uint64) {},
		func() {},
	)

	text, ok := PromptText(t.Context(), "搜其他番", "输入番剧名", "芙莉莲")
	require.True(t, ok)
	assert.Equal(t, "葬送的芙莉莲", text)

	withPromptHooks(t,
		func(uint64, string, string, string) (string, bool) {
			return "ignored", false
		},
		func(uint64) {},
		func() {},
	)
	text, ok = PromptText(t.Context(), "搜其他番", "输入番剧名", "")
	assert.False(t, ok)
	assert.Empty(t, text)
}

func TestDarwinPromptConcurrentGuardFocusesExisting(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var focused atomic.Int32

	withPromptHooks(t,
		func(uint64, string, string, string) (string, bool) {
			close(started)
			<-release
			return "机动战士高达", true
		},
		func(uint64) {},
		func() {
			focused.Add(1)
		},
	)

	type result struct {
		text string
		ok   bool
	}
	firstDone := make(chan result, 1)
	go func() {
		text, ok := PromptText(t.Context(), "搜其他番", "", "")
		firstDone <- result{text: text, ok: ok}
	}()

	<-started

	// 第二次并发调用不阻塞，立即返回 false 并尝试聚焦已有弹窗
	text, ok := PromptText(t.Context(), "搜其他番", "", "")
	assert.False(t, ok)
	assert.Empty(t, text)
	assert.Equal(t, int32(1), focused.Load())

	close(release)
	res := <-firstDone
	require.True(t, res.ok)
	assert.Equal(t, "机动战士高达", res.text)
}

func TestDarwinPromptMidFlightCancel(t *testing.T) {
	started := make(chan uint64, 1)
	cancelled := make(chan uint64, 1)

	withPromptHooks(t,
		func(token uint64, _, _, _ string) (string, bool) {
			started <- token
			got := <-cancelled
			assert.Equal(t, token, got)
			return "", false
		},
		func(token uint64) {
			cancelled <- token
		},
		func() {},
	)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		_, ok := PromptText(ctx, "搜其他番", "输入番剧名", "")
		done <- ok
	}()

	<-started
	cancel()

	select {
	case ok := <-done:
		assert.False(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("PromptText 未在 ctx 取消后及时返回")
	}
}

func TestDarwinPromptRealCGOCancelNoDeadlock(t *testing.T) {
	// 单测进程没有启动 NSApp run loop：真实 cgo 路径在 ctx 超时后必须通过
	// nagare_desktop_prompt_cancel 立即唤醒信号量返回，绝不死锁。
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	done := make(chan bool, 1)
	go func() {
		text, ok := PromptText(ctx, "搜其他番", "输入番剧名", "葬送的芙莉莲")
		assert.Empty(t, text)
		done <- ok
	}()

	select {
	case ok := <-done:
		assert.False(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("真实 cgo PromptText 在 ctx 取消后卡死")
	}
}
