package mpv

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 验收：磁力边下边播交给 mpv 的是本机流端点 URL，Launch 不得对它做本地存在性
// 预检 —— os.Stat 对 URL 必然失败，会在起 mpv 之前就把磁力播放挡死。
func TestLaunchSkipsStatForHTTPMediaPath(t *testing.T) {
	const streamURL = "http://127.0.0.1:8823/stream/deadbeefcafe/t/0123456789abcdef/2"

	_, err := Launch(context.Background(), LaunchOptions{
		MPVPath:   "/nonexistent/nagare/mpv",
		MediaPath: streamURL,
	})
	// 必然失败（mpv 路径是假的），但绝不能是「找不到要播放的文件」——
	// 那说明 URL 走进了本地文件预检。
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "找不到要播放的文件")
}

// 与上一条成对：分支的另一侧不能被顺手放宽 —— 本地路径的存在性预检
// 必须原样保留（「文件被移走」的第一道拦截）。
func TestLaunchStillChecksLocalMediaPath(t *testing.T) {
	_, err := Launch(context.Background(), LaunchOptions{
		MPVPath:   "/nonexistent/nagare/mpv",
		MediaPath: "/nonexistent/nagare/void.mkv",
	})
	require.ErrorContains(t, err, "找不到要播放的文件")
}

func TestIsRemoteURL(t *testing.T) {
	for _, p := range []string{
		"http://127.0.0.1:8823/stream/a/t/b/0",
		"https://example.test/x.mkv",
		"HTTP://127.0.0.1/x", // scheme 大小写不敏感
	} {
		assert.True(t, isRemoteURL(p), "%q 应判为远端地址", p)
	}
	for _, p := range []string{
		"/Volumes/媒体/番剧/ep01.mkv",
		"file:///Volumes/x.mkv", // 非 http(s)：仍按本地路径预检
		"",
	} {
		assert.False(t, isRemoteURL(p), "%q 不应判为远端地址", p)
	}
}

// URL 同样走 "--" 分隔，参数组装与本地路径没有分叉。
func TestBuildArgsPassesURLAfterSeparator(t *testing.T) {
	const streamURL = "http://127.0.0.1:8823/stream/cap/t/hash/0"
	args := buildArgs(LaunchOptions{MediaPath: streamURL}, "/tmp/nagare.sock")
	require.GreaterOrEqual(t, len(args), 2)
	assert.Equal(t, []string{"--", streamURL}, args[len(args)-2:])
}

// 网络流要带流式缓存参数；本地文件不带（本地读盘不存在供给跟不上的问题，
// cache-pause-initial 反而会让本地播放多等一拍）。
func TestBuildArgsStreamCacheOnlyForNetworkStreams(t *testing.T) {
	stream := buildArgs(LaunchOptions{MediaPath: "http://127.0.0.1:8823/stream/cap/t/hash/0", NetworkStream: true}, "/tmp/nagare.sock")
	for _, o := range streamCacheOptions {
		assert.Contains(t, stream, "--"+o.Name+"="+o.Value)
	}
	assert.Contains(t, stream, "--cache-pause-initial=yes")

	local := buildArgs(LaunchOptions{MediaPath: "/v/ep01.mkv"}, "/tmp/nagare.sock")
	for _, arg := range local {
		assert.NotContains(t, arg, "--cache", "本地文件不该带流式缓存参数：%s", arg)
	}
}

func TestBuildArgsPassesRemoteHeadersInStableOrder(t *testing.T) {
	args := buildArgs(LaunchOptions{
		MediaPath:   "https://media.example/ep.m3u8",
		HTTPHeaders: map[string]string{"User-Agent": "Nagare Test", "Referer": "https://source.example/"},
	}, "/tmp/nagare.sock")
	assert.Contains(t, args, "--http-header-fields-append=Referer: https://source.example/")
	assert.Contains(t, args, "--http-header-fields-append=User-Agent: Nagare Test")
	referer, userAgent := -1, -1
	for index, arg := range args {
		if arg == "--http-header-fields-append=Referer: https://source.example/" {
			referer = index
		}
		if arg == "--http-header-fields-append=User-Agent: Nagare Test" {
			userAgent = index
		}
	}
	assert.Less(t, referer, userAgent)
	assert.Equal(t, []string{"--", "https://media.example/ep.m3u8"}, args[len(args)-2:])
}

// Windows 桌面窗口：有父窗口时多带 --wid 与两条关闭项（mpv 自己的拖窗会把子窗口拖离宿主，拖放会绕过 nagare
// 的进度记账）；媒体照旧在最后。没有父窗口时一个都不带（命令行 mpv 的老路逐字节不变，golden 测试另有守着）。
func TestBuildArgsParentWindow(t *testing.T) {
	args := buildArgs(LaunchOptions{MediaPath: `C:\v\ep01.mkv`, ParentWindow: 0x2A0B4C}, `\\.\pipe\x`)
	assert.Contains(t, args, "--wid=2755404")
	assert.Contains(t, args, "--no-window-dragging")
	assert.Contains(t, args, "--drag-and-drop=no")
	assert.Equal(t, []string{"--", `C:\v\ep01.mkv`}, args[len(args)-2:])

	plain := buildArgs(LaunchOptions{MediaPath: `C:\v\ep01.mkv`}, `\\.\pipe\x`)
	for _, a := range plain {
		assert.NotContains(t, a, "wid")
		assert.NotContains(t, a, "window-dragging")
		assert.NotContains(t, a, "drag-and-drop")
	}
}

// 多条外挂字幕（如磁力种子配对的简体 + 繁体）：SubPath 在前、ExtraSubPaths 在后，去空去重；
// Argv 逐条输出 --sub-file=，Libmpv 输出多元素 sub-files 列表。
func TestLaunchSpecMultipleSubPaths(t *testing.T) {
	spec := NewLaunchSpec(LaunchOptions{
		MediaPath:     "http://127.0.0.1:8823/stream/cap/t/hash/0",
		SubPath:       "/subs/ep01.sc.ass",
		ExtraSubPaths: []string{"", "/subs/ep01.tc.ass", "/subs/ep01.sc.ass", "/subs/ep01.jp.srt"},
	}, "/run/nagare.sock")

	argv := spec.Argv()
	var subArgs []string
	for _, a := range argv {
		if len(a) >= len("--sub-file=") && a[:len("--sub-file=")] == "--sub-file=" {
			subArgs = append(subArgs, a)
		}
	}
	assert.Equal(t, []string{
		"--sub-file=/subs/ep01.sc.ass",
		"--sub-file=/subs/ep01.tc.ass",
		"--sub-file=/subs/ep01.jp.srt",
	}, subArgs)

	lib, err := spec.Libmpv()
	require.NoError(t, err)
	var subOpt *LibmpvOption
	for i := range lib.BeforeLoad {
		if lib.BeforeLoad[i].Name == "sub-files" {
			subOpt = &lib.BeforeLoad[i]
			break
		}
	}
	require.NotNil(t, subOpt, "BeforeLoad 里要有 sub-files")
	assert.Equal(t, OptionList, subOpt.Kind)
	assert.Equal(t, []string{"/subs/ep01.sc.ass", "/subs/ep01.tc.ass", "/subs/ep01.jp.srt"}, subOpt.List)

	// 只有 ExtraSubPaths、SubPath 为空时同样生效
	extraOnly := NewLaunchSpec(LaunchOptions{
		MediaPath:     "/v/ep01.mkv",
		ExtraSubPaths: []string{"/subs/a.ass", "/subs/b.ass"},
	}, "/run/nagare.sock")
	assert.Contains(t, extraOnly.Argv(), "--sub-file=/subs/a.ass")
	assert.Contains(t, extraOnly.Argv(), "--sub-file=/subs/b.ass")
}

func TestStreamCacheWaitOverride(t *testing.T) {
	opts := LaunchOptions{MediaPath: "http://127.0.0.1/t/hash/0", NetworkStream: true, CacheWaitSeconds: 16}
	args := buildArgs(opts, "/tmp/mpv.sock")
	assert.Contains(t, args, "--cache-pause-wait=16")
	assert.NotContains(t, args, "--cache-pause-wait=2")
	opts.NetworkStream = false
	assert.NotContains(t, buildArgs(opts, "/tmp/mpv.sock"), "--cache-pause-wait=16")
	assert.Contains(t, buildArgs(LaunchOptions{NetworkStream: true}, "/tmp/mpv.sock"), "--cache-pause-wait=2")
}

func TestTorrentSeekCache(t *testing.T) {
	opts := LaunchOptions{MediaPath: "http://127.0.0.1/t/hash/0", NetworkStream: true, TorrentStream: true}
	args := buildArgs(opts, "/tmp/mpv.sock")
	assert.Contains(t, args, "--demuxer-seekable-cache=yes")
	assert.Contains(t, args, "--demuxer-max-back-bytes=112MiB")
	assert.Contains(t, args, "--demuxer-max-bytes=192MiB")
	assert.NotContains(t, args, "--demuxer-max-bytes=256MiB")
	opts.TorrentStream = false
	assert.NotContains(t, buildArgs(opts, "/tmp/mpv.sock"), "--demuxer-max-back-bytes=112MiB")
}
