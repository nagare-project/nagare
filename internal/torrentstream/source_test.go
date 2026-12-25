package torrentstream

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
)

func newDetachedSource(t *testing.T, base string) *Source {
	t.Helper()
	engine := newTestEngine(t, filepath.Join(t.TempDir(), "torrent"))
	engine.streamBase = func() string { return base }
	attachFakeSession(engine)

	engine.mu.Lock()
	sess := engine.sess
	engine.mu.Unlock()

	sess.mu.Lock()
	sess.infohash = testInfohash
	sess.index = 3
	sess.item = library.Item{
		FileID:   "t:" + testInfohash + "/3",
		FileName: "[DBD-Raws][摇曳露营△][01][1080P][BDRip].mkv",
		Size:     1 << 30,
	}
	sess.mu.Unlock()
	return sess.newSource()
}

func TestSourceMPVPath(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{
			name: "常规能力 URL",
			base: "http://127.0.0.1:8590/stream/deadbeef",
			want: "http://127.0.0.1:8590/stream/deadbeef/t/" + testInfohash + "/3",
		},
		{
			name: "调用方多给了一个尾斜杠",
			base: "http://127.0.0.1:8590/stream/deadbeef/",
			want: "http://127.0.0.1:8590/stream/deadbeef/t/" + testInfohash + "/3",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, newDetachedSource(t, tc.base).MPVPath())
		})
	}
}

func TestSourceMPVPathFollowsCapabilityRotation(t *testing.T) {
	// 能力段每进程轮换，MPVPath 必须现算而不是构造时定死。
	engine := newTestEngine(t, filepath.Join(t.TempDir(), "torrent"))
	current := "http://127.0.0.1:8590/stream/aaaa"
	engine.streamBase = func() string { return current }
	attachFakeSession(engine)
	engine.mu.Lock()
	sess := engine.sess
	engine.mu.Unlock()
	sess.mu.Lock()
	sess.infohash, sess.index = testInfohash, 0
	sess.mu.Unlock()

	src := sess.newSource()
	require.Contains(t, src.MPVPath(), "/stream/aaaa/")
	current = "http://127.0.0.1:8590/stream/bbbb"
	assert.Contains(t, src.MPVPath(), "/stream/bbbb/")
}

func TestSourceItemCarriesParsedFields(t *testing.T) {
	src := newDetachedSource(t, "http://127.0.0.1:8590/stream/deadbeef")
	item := src.Item()
	assert.Equal(t, "t:"+testInfohash+"/3", item.FileID, "FileID 稳定且跨会话可续播")
	assert.Empty(t, item.AbsPath, "磁力来源没有本地路径")
	assert.Zero(t, item.MTimeMs)
}

// 作品身份挂在副本上：原来的 Source 不受影响，副本仍指向同一条流。
func TestSourceWithMatchHintsReturnsCopy(t *testing.T) {
	src := newDetachedSource(t, "http://127.0.0.1:8590/stream/deadbeef")
	titles := []string{"葬送的芙莉莲", "Sousou no Frieren"}
	hinted := src.WithMatchHints(154587, titles)
	titles[0] = "被改掉了"

	id, got := hinted.MatchHints()
	assert.Equal(t, 154587, id)
	assert.Equal(t, []string{"葬送的芙莉莲", "Sousou no Frieren"}, got, "调用方之后改切片不影响已交出的身份")
	got[1] = "也被改掉了"
	_, again := hinted.MatchHints()
	assert.Equal(t, "Sousou no Frieren", again[1], "交出去的是副本")

	id, got = src.MatchHints()
	assert.Zero(t, id, "原 Source 不带身份")
	assert.Empty(t, got)
	assert.Equal(t, src.MPVPath(), hinted.MPVPath())
	assert.Equal(t, src.Item(), hinted.Item())
}

func TestSourceSubPathsCopyAndWithMatchHints(t *testing.T) {
	src := newDetachedSource(t, "http://127.0.0.1:8590/stream/deadbeef")
	assert.Nil(t, src.SubPaths(), "无外挂字幕时返回 nil")

	subs := []string{"/cache/nagare-subs/abc-3/ep01.sc.ass", "/cache/nagare-subs/abc-3/ep01.tc.ass"}
	withSubs := src.backend.(*session).newSource(subs...)
	subs[0] = "/mutated"

	got := withSubs.SubPaths()
	require.Equal(t, []string{"/cache/nagare-subs/abc-3/ep01.sc.ass", "/cache/nagare-subs/abc-3/ep01.tc.ass"}, got)
	got[1] = "/also-mutated"
	assert.Equal(t, "/cache/nagare-subs/abc-3/ep01.tc.ass", withSubs.SubPaths()[1], "SubPaths 必须返回副本")

	hinted := withSubs.WithMatchHints(154587, []string{"Frieren"})
	assert.Equal(t, withSubs.SubPaths(), hinted.SubPaths(), "WithMatchHints 必须保留外挂字幕路径")
	hintedGot := hinted.SubPaths()
	hintedGot[0] = "/changed"
	assert.Equal(t, "/cache/nagare-subs/abc-3/ep01.sc.ass", withSubs.SubPaths()[0])
	assert.Equal(t, "/cache/nagare-subs/abc-3/ep01.sc.ass", hinted.SubPaths()[0])
}

func TestSourceProbeFailsWhenSessionGone(t *testing.T) {
	src := newDetachedSource(t, "http://127.0.0.1:8590/stream/deadbeef")
	err := src.Probe(context.Background())
	require.Error(t, err, "会话没有选定文件时不该让 mpv 起来")
	var e *errs.E
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CategoryTorrent, e.Category)
	assert.NotEmpty(t, e.Recovery)
}

func TestSourceHash16MFailsSoftlyWhenSessionGone(t *testing.T) {
	src := newDetachedSource(t, "http://127.0.0.1:8590/stream/deadbeef")
	_, err := src.Hash16M(context.Background())
	require.Error(t, err)
	var e *errs.E
	require.ErrorAs(t, err, &e)
	assert.Equal(t, errs.CategoryTorrent, e.Category)
	assert.Contains(t, e.Recovery, "弹幕", "哈希失败只降级弹幕，不该影响播放")
}

type stubSourceBackend struct {
	mpvPath  string
	probeErr error
	hash     string
	hashErr  error
	prev     *FileChoice
	next     *FileChoice
	sibling  *Source
}

func (b *stubSourceBackend) MPVPath(infohash string, index int) string {
	if b.mpvPath != "" {
		return b.mpvPath
	}
	return "http://127.0.0.1:8590/stream/test/t/" + infohash + "/" + string(rune('0'+index))
}
func (b *stubSourceBackend) Probe(context.Context, string, int) error { return b.probeErr }
func (b *stubSourceBackend) Hash16M(context.Context, string, int) (string, error) {
	return b.hash, b.hashErr
}
func (b *stubSourceBackend) Siblings(string, int) (*FileChoice, *FileChoice) { return b.prev, b.next }
func (b *stubSourceBackend) OpenSibling(context.Context, *Source, int) (*Source, error) {
	return b.sibling, nil
}

func TestNewSourceDelegatesToBackend(t *testing.T) {
	ep := 2
	discarded := false
	backend := &stubSourceBackend{
		mpvPath: "http://127.0.0.1:8590/stream/cap/t/" + testInfohash + "/1",
		hash:    "0123456789abcdef",
		next:    &FileChoice{Index: 2, Name: "ep02.mkv", Episode: &ep},
	}
	backend.sibling = NewSource(backend, library.Item{FileID: TorrentFileID(testInfohash, 2)}, testInfohash, 2, nil, nil)

	src := NewSource(backend, library.Item{FileID: TorrentFileID(testInfohash, 1)}, testInfohash, 1, []string{"/tmp/sub.ass"}, func() { discarded = true })
	src = src.WithMatchHints(42, []string{"Title"})

	assert.Equal(t, backend.mpvPath, src.MPVPath())
	require.NoError(t, src.Probe(context.Background()))
	sum, err := src.Hash16M(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "0123456789abcdef", sum)
	assert.Equal(t, []string{"/tmp/sub.ass"}, src.SubPaths())

	prev, next := src.Siblings()
	assert.Nil(t, prev)
	require.NotNil(t, next)
	assert.Equal(t, 2, next.Index)

	sib, err := src.OpenSibling(context.Background(), 1)
	require.NoError(t, err)
	id, titles := sib.MatchHints()
	assert.Equal(t, 42, id)
	assert.Equal(t, []string{"Title"}, titles)

	src.Discard()
	assert.True(t, discarded)
}
