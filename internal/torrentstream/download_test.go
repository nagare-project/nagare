package torrentstream

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/anacrolix/generics"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
)

// 下载器的测试与边下边播的集成测试同一个原则：同进程做种、全程不出网。
// 注入是替换包级变量 newDownloadClient，所以这些用例同样不能并行。

func offlineDownloadClient(bool) (*torrent.Client, error) {
	tc := newDownloadClientConfig(false)
	tc.NoDHT = true
	tc.DisableTrackers = true
	tc.DisablePEX = true
	tc.DisableIPv6 = true // 同 startSeeder：只走 127.0.0.1
	tc.Slogger = slog.New(slog.DiscardHandler)
	return torrent.NewClient(tc)
}

type downloadFixture struct {
	t         *testing.T
	st        *store.Store
	root      string
	mu        sync.Mutex
	completed []string
}

func newDownloadFixture(t *testing.T) *downloadFixture {
	t.Helper()
	prev := newDownloadClient
	newDownloadClient = offlineDownloadClient
	t.Cleanup(func() { newDownloadClient = prev })
	st, err := store.Open(filepath.Join(t.TempDir(), "state.json"))
	require.NoError(t, err)
	return &downloadFixture{t: t, st: st, root: t.TempDir()}
}

func (f *downloadFixture) downloader() *Downloader {
	d := NewDownloader(DownloaderOptions{
		Store: f.st,
		Root:  func() string { return f.root },
		OnComplete: func(root string) {
			f.mu.Lock()
			f.completed = append(f.completed, root)
			f.mu.Unlock()
		},
	})
	f.t.Cleanup(func() { require.NoError(f.t, d.Close()) })
	return d
}

func (f *downloadFixture) completions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.completed...)
}

// waitState 等任务进入某个状态（或超时失败）。
func (f *downloadFixture) waitState(id, state string) store.Download {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if rec, ok := f.st.Download(id); ok && rec.State == state {
			return rec
		}
		time.Sleep(20 * time.Millisecond)
	}
	rec, _ := f.st.Download(id)
	f.t.Fatalf("任务 %s 没有进入 %s，当前：%+v", id, state, rec)
	return store.Download{}
}

// downloadSeederKeepAlive 是下载用例里做种方的保活间隔（anacrolix 默认 1 分钟）。
//
// 起因是 anacrolix v1.61.0 的连接写协程会丢唤醒（上游 anacrolix/torrent#1070）：它先 fillWriteBuffer、
// 放掉 client 锁，之后才去取唤醒通道，落在这段空档里的 tickleWriter 直接作废，写协程一直睡到保活
// 计时器到点。做种方读完一块数据、放进待发队列时撞上这个空档，那一块就压在它手里 60 秒；下载方
// 这一批请求只差这一块，按 anacrolix 的成批请求不会补发，整条连接停住，用例在 30 秒上超时
// （CI run 39813377215 失败时的状态与本地复现一致）。
//
// v1.62.0 已带上修复（#1078 先取唤醒通道再填缓冲、#1071 停下之前重新给保活上弦，见
// peer-conn-msg-writer.go），这里的 1 秒保活不再是必需的。先留着当纵深防御：做种方在这里只是扮演
// 对端，它的上传路径不是被测对象，保活短一点不影响要测的东西；等 v1.62.0 在 CI 上跑过一段时间、
// 确认这类超时不再出现，再改回默认值。下载器自己的 client 不改 —— 它那一侧真卡住了照样会让用例失败。
//
// 只用在下载用例：边下边播的用例里下载方会阶段性地不 interested，v1.61.0 的保活计时器只在写出东西
// 之后才重新上弦，那种空闲期里到点一次就再也不响，间隔调短反而更容易落进这种状态（v1.62.0 的
// #1071 修的就是这一点，但边下边播的用例从来不需要这个保活，不去动它们）。
const downloadSeederKeepAlive = time.Second

// startDownloadSeeder 是下载用例用的做种方：startSeeder 加上更短的保活（见 downloadSeederKeepAlive）。
func startDownloadSeeder(t *testing.T, dataDir string, mi *metainfo.MetaInfo) *torrent.Torrent {
	t.Helper()
	return startSeeder(t, dataDir, mi, func(cfg *torrent.ClientConfig) {
		cfg.KeepAliveTimeout = downloadSeederKeepAlive
	})
}

// linkDownloadSeeder 把做种方接到下载器的监听端口（client 懒建、关了又建时端口会变，所以反复喂）。
func linkDownloadSeeder(t *testing.T, seedTor *torrent.Torrent, d *Downloader) {
	t.Helper()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if port := d.listenPort(); port > 0 {
				seedTor.AddPeers([]torrent.PeerInfo{{
					Addr:    torrent.StringAddr(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))),
					Source:  torrent.PeerSourceDirect,
					Trusted: true,
				}})
			}
			select {
			case <-stop:
				return
			case <-time.After(linkRetryInterval):
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
	})
}

func TestDownloadCompletesIntoRootAndLeavesNoStaging(t *testing.T) {
	f := newDownloadFixture(t)
	seedDir := t.TempDir()
	magnet, mi, data := buildTestTorrent(t, seedDir, "Show", testFile{name: "01.mkv", size: 2 << 20}, testFile{name: "02.mkv", size: 1 << 20})
	seedTor := startDownloadSeeder(t, seedDir, mi)
	d := f.downloader()
	linkDownloadSeeder(t, seedTor, d)

	view, err := d.Add(context.Background(), DownloadRequest{Magnet: magnet, Title: "[Group] Show 01-02"})
	require.NoError(t, err)
	assert.Equal(t, mi.HashInfoBytes().HexString(), view.ID)
	assert.Equal(t, store.DownloadMetadata, view.State)

	rec := f.waitState(view.ID, store.DownloadDone)
	assert.Equal(t, []string{filepath.Join(f.root, "Show")}, rec.Paths)
	assert.Equal(t, "Show", rec.Name)
	assert.Equal(t, int64(3<<20), rec.Size)
	for name, want := range data {
		got, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(name)))
		require.NoError(t, err)
		assert.Equal(t, want, got, "%s 内容要与做种方逐字节一致", name)
	}
	assert.NoDirExists(t, filepath.Join(f.root, library.IncompleteDirName), "下完不留暂存目录")
	assert.Equal(t, []string{f.root}, f.completions(), "下完通知重扫一次")
	assert.Zero(t, d.listenPort(), "没有在下的任务就关掉 client，不出网")

	views := d.List()
	require.Len(t, views, 1)
	assert.Equal(t, int64(3<<20), views[0].BytesDone)
}

func TestDownloadSingleFileCreatesFolderAndDoesNotOverwriteExisting(t *testing.T) {
	f := newDownloadFixture(t)
	seedDir := t.TempDir()
	magnet, mi, data := buildTestTorrent(t, seedDir, "", testFile{name: "movie.mkv", size: 1 << 20})
	// 预先放一个同名目录和文件，确认下载不会覆盖已有内容，而是建「movie (2).mkv/movie.mkv」
	require.NoError(t, os.MkdirAll(filepath.Join(f.root, "movie.mkv"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.root, "movie.mkv", "movie.mkv"), []byte("用户自己的文件"), 0o600))
	seedTor := startDownloadSeeder(t, seedDir, mi)
	d := f.downloader()
	linkDownloadSeeder(t, seedTor, d)

	view, err := d.Add(context.Background(), DownloadRequest{Magnet: magnet})
	require.NoError(t, err)
	rec := f.waitState(view.ID, store.DownloadDone)
	target := filepath.Join(f.root, "movie (2).mkv", "movie.mkv")
	assert.Equal(t, []string{target}, rec.Paths)
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, data["movie.mkv"], got)
	mine, err := os.ReadFile(filepath.Join(f.root, "movie.mkv", "movie.mkv"))
	require.NoError(t, err)
	assert.Equal(t, "用户自己的文件", string(mine))
}

func TestMoveCompletedSingleFileAndBoundaries(t *testing.T) {
	t.Run("单文件按完整视频名建文件夹", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		name := "[ANi] Show.S02 - 01 [1080P].mp4"
		require.NoError(t, os.WriteFile(filepath.Join(staging, name), []byte("video"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, metaFileName), []byte("meta"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, boltFileName), []byte("bolt"), 0o600))

		paths, err := moveCompleted(staging, root)
		require.NoError(t, err)
		want := filepath.Join(root, name, name)
		assert.Equal(t, []string{want}, paths)
		got, err := os.ReadFile(want)
		require.NoError(t, err)
		assert.Equal(t, "video", string(got))
	})

	t.Run("跳过 macOS ExFAT AppleDouble 与系统噪声文件（单文件）", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		name := "[Nekomoe kissaten][Seitokai ni mo Ana wa Aru!][10][1080p][JPSC].mp4"
		// 写入超过 1MB 的视频内容，顺带验证 library.ScanDir 识别为深度 0 单集包目录
		video := make([]byte, 2<<20)
		require.NoError(t, os.WriteFile(filepath.Join(staging, name), video, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "._"+name), []byte("appledouble"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "._"+metaFileName), []byte("appledouble-meta"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "._"+boltFileName), []byte("appledouble-bolt"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, ".DS_Store"), []byte("ds"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "Thumbs.db"), []byte("thumbs"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "desktop.ini"), []byte("ini"), 0o600))

		paths, err := moveCompleted(staging, root)
		require.NoError(t, err)
		wantDir := filepath.Join(root, name)
		wantFile := filepath.Join(wantDir, name)
		assert.Equal(t, []string{wantFile}, paths)

		dirEntries, err := os.ReadDir(wantDir)
		require.NoError(t, err)
		require.Len(t, dirEntries, 1, "只应挪入真实下载文件，不带入 ._* 等系统噪声文件")
		assert.Equal(t, name, dirEntries[0].Name())

		scan, err := library.ScanDir(root)
		require.NoError(t, err)
		require.Len(t, scan.Files, 1)
		assert.Equal(t, name, scan.Files[0].RelPath, "单集包目录应以深度 0 路径产出，与盘里其它番剧聚类一致")
		assert.Equal(t, wantFile, scan.Files[0].AbsPath)
	})

	t.Run("跳过 macOS ExFAT AppleDouble（合集目录不套娃）", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(staging, "Show"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "Show", "01.mkv"), []byte("ep1"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "._Show"), []byte("appledouble"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "._"+metaFileName), []byte("appledouble-meta"), 0o600))

		paths, err := moveCompleted(staging, root)
		require.NoError(t, err)
		wantDir := filepath.Join(root, "Show")
		assert.Equal(t, []string{wantDir}, paths)
		got, err := os.ReadFile(filepath.Join(wantDir, "01.mkv"))
		require.NoError(t, err)
		assert.Equal(t, "ep1", string(got))
	})

	t.Run("同名普通文件占用时自动避让且保留视频扩展名", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "ep01.mkv"), []byte("existing"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "ep01.mkv"), []byte("new"), 0o600))

		paths, err := moveCompleted(staging, root)
		require.NoError(t, err)
		want := filepath.Join(root, "ep01 (2).mkv", "ep01.mkv")
		assert.Equal(t, []string{want}, paths)
		got, err := os.ReadFile(want)
		require.NoError(t, err)
		assert.Equal(t, "new", string(got))
	})

	t.Run("合集目录不套娃且重名不拆点号", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "Show.1080p"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(staging, "Show.1080p"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "Show.1080p", "01.mkv"), []byte("ep1"), 0o600))

		paths, err := moveCompleted(staging, root)
		require.NoError(t, err)
		wantDir := filepath.Join(root, "Show.1080p (2)")
		assert.Equal(t, []string{wantDir}, paths)
		got, err := os.ReadFile(filepath.Join(wantDir, "01.mkv"))
		require.NoError(t, err)
		assert.Equal(t, "ep1", string(got))
	})

	t.Run("边界文件名派生目录名", func(t *testing.T) {
		assert.Equal(t, "movie.mkv", folderNameForSingleFile("movie.mkv"))
		assert.Equal(t, "foo .mkv", folderNameForSingleFile("foo .mkv "))
		assert.Equal(t, "foo", folderNameForSingleFile("foo.."))
		assert.Equal(t, "episode01", folderNameForSingleFile("episode01"))
		assert.Equal(t, ".hidden", folderNameForSingleFile(".hidden"))
		assert.Equal(t, "movie", folderNameWithoutExt("movie.mkv"))
		assert.Equal(t, "foo", folderNameWithoutExt("foo .mkv"))
		assert.Equal(t, "foo", folderNameWithoutExt("foo..mkv"))
		assert.Equal(t, ".hidden", folderNameWithoutExt(".hidden"))
		assert.Equal(t, "movie (2).mkv", numberedDirName("movie.mkv", 2))
		assert.Equal(t, "movie (2).MKV", numberedDirName("movie.MKV", 2))
		assert.Equal(t, "foo (2).mkv", numberedDirName("foo .mkv", 2))
		assert.Equal(t, ".mkv (2)", numberedDirName(".mkv", 2))
		assert.Equal(t, "Show.1080p (2)", numberedDirName("Show.1080p", 2))
		assert.True(t, isStagingNoise("THUMBS.DB"))
		assert.True(t, isStagingNoise("Desktop.ini"))
		assert.True(t, isStagingNoise(".ds_store"))
	})

	t.Run("并发落盘同名文件各自建目录不覆盖", func(t *testing.T) {
		root := t.TempDir()
		const n = 8
		stagings := make([]string, n)
		for i := range n {
			stagings[i] = t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(stagings[i], "ep.mkv"), []byte(fmt.Sprintf("v-%d", i)), 0o600))
		}

		start := make(chan struct{})
		results := make([][]string, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i], errs[i] = moveCompleted(stagings[i], root)
			}()
		}
		close(start)
		wg.Wait()

		seen := map[string]bool{}
		for i := range n {
			require.NoError(t, errs[i])
			require.Len(t, results[i], 1)
			p := results[i][0]
			assert.False(t, seen[p], "并发落盘不能撞到同一路径：%s", p)
			seen[p] = true
			got, err := os.ReadFile(p)
			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("v-%d", i), string(got))
		}
	})

	t.Run("多条目散落顶层优先按视频名去扩展名建普通目录且保留外挂字幕扫描", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		video := make([]byte, 2<<20)
		require.NoError(t, os.WriteFile(filepath.Join(staging, "00-README.txt"), []byte("info"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "[ANi] Show - 01.mkv"), video, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "[ANi] Show - 01.ass"), []byte("[Script Info]"), 0o600))

		paths, err := moveCompleted(staging, root)
		require.NoError(t, err)
		wantDir := filepath.Join(root, "[ANi] Show - 01")
		assert.Equal(t, []string{
			filepath.Join(wantDir, "00-README.txt"),
			filepath.Join(wantDir, "[ANi] Show - 01.ass"),
			filepath.Join(wantDir, "[ANi] Show - 01.mkv"),
		}, paths)

		scan, err := library.ScanDir(root)
		require.NoError(t, err)
		require.Len(t, scan.Files, 2, "普通目录应递归扫出视频和外挂字幕，不能被单集包目录吞掉字幕")
		kinds := map[string]string{}
		for _, f := range scan.Files {
			kinds[f.Kind] = f.RelPath
		}
		assert.Equal(t, "[ANi] Show - 01/[ANi] Show - 01.mkv", kinds["video"])
		assert.Equal(t, "[ANi] Show - 01/[ANi] Show - 01.ass", kinds["subtitle"])
	})

	t.Run("多条目中途重命名失败时回滚已挪动条目并清理空目录", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(staging, "a.mkv"), []byte("va"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "b.ass"), []byte("sb"), 0o600))

		boom := errors.New("simulated rename failure")
		paths, err := moveCompletedWithRename(staging, root, func(oldpath, newpath string) error {
			if filepath.Base(oldpath) == "b.ass" {
				return boom
			}
			return os.Rename(oldpath, newpath)
		})
		require.ErrorIs(t, err, boom)
		assert.Nil(t, paths)
		assert.NoDirExists(t, filepath.Join(root, "a"), "失败时不应在下载目录留下空目录或半残文件")
		gotA, err := os.ReadFile(filepath.Join(staging, "a.mkv"))
		require.NoError(t, err)
		assert.Equal(t, "va", string(gotA), "已挪出的条目必须回滚回暂存目录")
		gotB, err := os.ReadFile(filepath.Join(staging, "b.ass"))
		require.NoError(t, err)
		assert.Equal(t, "sb", string(gotB))
	})

	t.Run("合集目录改名遇并发撞名时顺延编号重试", func(t *testing.T) {
		root := t.TempDir()
		staging := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(staging, "Show"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(staging, "Show", "01.mkv"), []byte("ep1"), 0o600))

		attempts := 0
		paths, err := moveCompletedWithRename(staging, root, func(oldpath, newpath string) error {
			attempts++
			if attempts == 1 {
				return fs.ErrExist
			}
			return os.Rename(oldpath, newpath)
		})
		require.NoError(t, err)
		assert.Equal(t, 2, attempts)
		assert.Equal(t, []string{filepath.Join(root, "Show (2)")}, paths)
		got, err := os.ReadFile(filepath.Join(root, "Show (2)", "01.mkv"))
		require.NoError(t, err)
		assert.Equal(t, "ep1", string(got))
	})
}

func TestDownloadRefusesPrivateTorrent(t *testing.T) {
	f := newDownloadFixture(t)
	seedDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(seedDir, "pt.mkv"), deterministicBytes(1<<20, 7), 0o600))
	private := true
	info := metainfo.Info{PieceLength: testPieceLength, Private: &private}
	require.NoError(t, info.BuildFromFilePath(filepath.Join(seedDir, "pt.mkv")))
	mi := &metainfo.MetaInfo{}
	mi.SetDefaults()
	infoBytes, err := bencode.Marshal(info)
	require.NoError(t, err)
	mi.InfoBytes = infoBytes
	magnet := metainfo.Magnet{InfoHash: mi.HashInfoBytes(), DisplayName: "pt.mkv"}.String()
	seedTor := startDownloadSeeder(t, seedDir, mi)
	d := f.downloader()
	linkDownloadSeeder(t, seedTor, d)

	view, err := d.Add(context.Background(), DownloadRequest{Magnet: magnet})
	require.NoError(t, err)
	rec := f.waitState(view.ID, store.DownloadFailed)
	assert.Contains(t, rec.Error, "私有站")
	assert.NoDirExists(t, stagingDir(f.root, view.ID), "私有种子的数据一个字节都不留")
	assert.Empty(t, f.completions())
}

func TestDownloadResumesAfterRestart(t *testing.T) {
	f := newDownloadFixture(t)
	seedDir := t.TempDir()
	magnet, mi, data := buildTestTorrent(t, seedDir, "Show", testFile{name: "01.mkv", size: 1 << 20})
	seedTor := startDownloadSeeder(t, seedDir, mi)

	// 第一次：没有任何分享者，任务停在找元数据，然后 nagare 退出
	first := NewDownloader(DownloaderOptions{Store: f.st, Root: func() string { return f.root }})
	view, err := first.Add(context.Background(), DownloadRequest{Magnet: magnet})
	require.NoError(t, err)
	require.NoError(t, first.Close())
	rec, ok := f.st.Download(view.ID)
	require.True(t, ok)
	assert.Equal(t, store.DownloadMetadata, rec.State, "退出不改任务状态，下次接着下")

	// 第二次启动：Resume 接着下
	second := f.downloader()
	linkDownloadSeeder(t, seedTor, second)
	second.Resume()
	f.waitState(view.ID, store.DownloadDone)
	got, err := os.ReadFile(filepath.Join(f.root, "Show", "01.mkv"))
	require.NoError(t, err)
	assert.Equal(t, data["Show/01.mkv"], got)
}

// 上次最后一片刚记成完成、还没来得及挪出暂存目录 nagare 就退出了：重启后一个分享者都没有，
// 也必须直接收尾。这条路上种子在 AddTorrentSpec 里就已经是「完成」，早于 run 开始等它 ——
// 等法必须是电平（每轮重新看 Complete()），不能是只认之后那次变化的边沿。
func TestDownloadResumeFinishesWhenAlreadyCompleteOnDisk(t *testing.T) {
	f := newDownloadFixture(t)
	magnet, mi, data := buildTestTorrent(t, t.TempDir(), "Show", testFile{name: "01.mkv", size: 1 << 20})
	id := mi.HashInfoBytes().HexString()
	staging := stagingDir(f.root, id)
	require.NoError(t, os.MkdirAll(filepath.Join(staging, "Show"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(staging, "Show", "01.mkv"), data["Show/01.mkv"], 0o600))
	require.NoError(t, writeMetaFile(staging, mi))
	completion, err := storage.NewBoltPieceCompletion(staging)
	require.NoError(t, err)
	info, err := mi.UnmarshalInfo()
	require.NoError(t, err)
	for i := range info.NumPieces() {
		require.NoError(t, completion.Set(metainfo.PieceKey{InfoHash: mi.HashInfoBytes(), Index: i}, generics.Some(true)))
	}
	require.NoError(t, completion.Close())
	require.NoError(t, f.st.PutDownload(store.Download{
		ID: id, Magnet: magnet, Root: f.root, State: store.DownloadDownloading,
		Name: "Show", Size: 1 << 20, AddedAt: time.Now().UnixMilli(),
	}))

	d := f.downloader()
	d.Resume()
	rec := f.waitState(id, store.DownloadDone)
	assert.Equal(t, []string{filepath.Join(f.root, "Show")}, rec.Paths)
	got, err := os.ReadFile(filepath.Join(f.root, "Show", "01.mkv"))
	require.NoError(t, err)
	assert.Equal(t, data["Show/01.mkv"], got)
	assert.NoDirExists(t, staging)
	assert.Equal(t, []string{f.root}, f.completions())
}

func TestDownloadRemoveStopsAndDeletesStaging(t *testing.T) {
	f := newDownloadFixture(t)
	magnet, mi, _ := buildTestTorrent(t, t.TempDir(), "Show", testFile{name: "01.mkv", size: 1 << 20})
	d := f.downloader()
	view, err := d.Add(context.Background(), DownloadRequest{Magnet: magnet})
	require.NoError(t, err)
	assert.DirExists(t, stagingDir(f.root, view.ID))
	assert.NotZero(t, d.listenPort(), "有在下的任务才起 client")

	again, err := d.Add(context.Background(), DownloadRequest{Magnet: magnet})
	require.NoError(t, err)
	assert.Equal(t, view.ID, again.ID, "同一个种子再点一次下载，返回同一条任务")
	assert.Len(t, d.List(), 1)

	removed, err := d.Remove(mi.HashInfoBytes().HexString())
	require.NoError(t, err)
	assert.True(t, removed)
	assert.NoDirExists(t, filepath.Join(f.root, library.IncompleteDirName))
	assert.Empty(t, d.List())
	assert.Zero(t, d.listenPort())
}

func TestDownloadConcurrentAddsStartOnce(t *testing.T) {
	f := newDownloadFixture(t)
	magnet, _, _ := buildTestTorrent(t, t.TempDir(), "Show", testFile{name: "01.mkv", size: 1 << 20})
	d := f.downloader()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = d.Add(context.Background(), DownloadRequest{Magnet: magnet})
		}()
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	views := d.List()
	require.Len(t, views, 1)
	assert.Equal(t, store.DownloadMetadata, views[0].State, "同时点几次也只起一条，不会因为抢同一个进度文件把任务标成失败")
}

func TestDownloadRejectsBadInput(t *testing.T) {
	f := newDownloadFixture(t)
	d := f.downloader()
	_, err := d.Add(context.Background(), DownloadRequest{})
	require.Error(t, err)
	_, err = d.Add(context.Background(), DownloadRequest{Magnet: "https://example.invalid/a.torrent"})
	require.Error(t, err)
	_, err = d.Add(context.Background(), DownloadRequest{Magnet: "magnet:?dn=没有infohash"})
	require.Error(t, err)

	f.root = "relative/dir"
	_, err = d.Add(context.Background(), DownloadRequest{Magnet: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"})
	require.Error(t, err)
	assert.Empty(t, d.List())
}

func TestDownloadProgressMonotonicAndNetworkRate(t *testing.T) {
	const total int64 = 100 << 20 // 100 MiB
	task := &downloadTask{}
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	// 初始采样：还没有速率差值
	task.recordSample(t0, 0, 10<<20, total, false)
	assert.Equal(t, int64(10<<20), task.maxDone)
	assert.Zero(t, task.rate)

	// 1 秒后收到 4 MiB，BytesCompleted 上涨到 14 MiB
	task.recordSample(t0.Add(time.Second), 4<<20, 14<<20, total, false)
	assert.Equal(t, int64(14<<20), task.maxDone)
	assert.Equal(t, int64(4<<20), task.rate)

	// 模拟一片 16 MiB 校验失败：BytesCompleted 回退到 6 MiB，但网络仍新收了 2 MiB
	// 进度不能倒退，下载速度也不应掉成 0 B/s
	task.recordSample(t0.Add(2*time.Second), 6<<20, 6<<20, total, false)
	assert.Equal(t, int64(14<<20), task.maxDone, "分片校验失败时进度高水位不回退")
	assert.Equal(t, int64(2<<20), task.rate, "速度按网络接收字节算，不因分片作废掉成 0")
	assert.Equal(t, int64(14<<20), task.recordDone(6<<20, total, false))

	// 最后一片尚未通过校验（complete=false）时，即使 BytesCompleted 暂时等于 total 也只给到 total-1
	assert.Equal(t, total-1, task.recordDone(total, total, false))
	assert.Equal(t, total-1, task.recordDone(total+100, total, false))

	// 全量校验完成后允许到达 total（100%），且迟到的 complete=false 旧快照不会把高水位拉回 total-1
	assert.Equal(t, total, task.recordDone(total, total, true))
	assert.Equal(t, total, task.recordDone(total, total, false))
}

func TestDownloadProgressBoundaries(t *testing.T) {
	task := &downloadTask{}
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	assert.Equal(t, int64(0), clampDone(-5, 100, false))
	assert.Equal(t, int64(0), clampDone(10, 1, false))
	assert.Equal(t, int64(1), clampDone(10, 1, true))
	assert.Equal(t, int64(42), clampDone(42, 0, false))

	// 同时间戳或间隔不足 minSampleSeconds 时跳过采样且不丢弃中间字节
	task.recordSample(t0, 1000, 0, 100, false)
	task.recordSample(t0, 2000, 0, 100, false)
	assert.Zero(t, task.rate)
	task.recordSample(t0.Add(time.Second), 3000, 0, 100, false)
	assert.Equal(t, int64(2000), task.rate, "跳过同时间戳采样后，下一秒仍应计入全部新增字节")
	// readBytes 倒退不产生负速率
	task.recordSample(t0.Add(2*time.Second), 500, 0, 100, false)
	assert.Zero(t, task.rate)
}

func TestDownloadLogHandlerFiltering(t *testing.T) {
	var lines []string
	h := newDownloadLogHandler(func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	logger := slog.New(h)

	assert.False(t, h.Enabled(context.Background(), slog.LevelDebug))
	assert.True(t, h.Enabled(context.Background(), slog.LevelInfo))

	logger.Debug("piece failed hash at debug")
	logger.Info("routine tracker announce")
	logger.Warn("tracker announce error", "url", "https://tracker.example/?passkey=secret")
	assert.Empty(t, lines, "Debug、常规 Info 与非分片告警（防 tracker passkey 落盘）均不输出")

	logger.Info("piece failed hash. banning peer", "piece", 7, "peer", "1.2.3.4:5678", slog.Group("peer", "ip", "5.6.7.8"), "failedPeers", "9.9.9.9")
	logger.With(slog.Group("torrent", "ih", "abc"), slog.Group("empty")).
		WithGroup("storage").
		Warn("error flushing completed piece", slog.Group("", "piece", 3))
	logger.Error("error marking piece complete", "err", "io error")

	require.Len(t, lines, 3)
	assert.Contains(t, lines[0], "piece failed hash. banning peer")
	assert.Contains(t, lines[0], "piece=7")
	assert.NotContains(t, lines[0], "1.2.3.4", "不输出 peer 地址")
	assert.NotContains(t, lines[0], "5.6.7.8", "不输出 peer 组属性")
	assert.NotContains(t, lines[0], "9.9.9.9", "不输出 failedPeers 地址")
	assert.Contains(t, lines[1], "torrent.ih=abc")
	assert.NotContains(t, lines[1], "empty")
	assert.Contains(t, lines[1], "storage.piece=3")
	assert.Contains(t, lines[2], "error marking piece complete")
	assert.Contains(t, lines[2], "err=io error")

	// nil printf 不 panic
	assert.NotPanics(t, func() {
		slog.New(newDownloadLogHandler(nil)).Error("error marking piece complete")
	})
}

func TestDownloadClientConfig(t *testing.T) {
	tc := newDownloadClientConfig(false)
	assert.True(t, tc.NoDefaultPortForwarding)
	assert.False(t, tc.Seed)
	assert.Zero(t, tc.ListenPort)
	assert.True(t, tc.DisableWebseeds)
	assert.True(t, tc.DisableWebtorrent)
	assert.NotNil(t, tc.DefaultStorage)
	require.NotNil(t, tc.Slogger)
	assert.IsType(t, &downloadLogHandler{}, tc.Slogger.Handler())
	assert.Equal(t, int64(downloadMaxUnverifiedBytes), tc.MaxUnverifiedBytes)
	assert.Equal(t, downloadEstablishedConns, tc.EstablishedConnsPerTorrent)
	assert.Equal(t, downloadHalfOpenConns, tc.HalfOpenConnsPerTorrent)
	assert.Equal(t, downloadTotalHalfOpenConns, tc.TotalHalfOpenConns)
	assert.Equal(t, downloadPeersLowWater, tc.TorrentPeersLowWater)
	assert.Equal(t, downloadPeersHighWater, tc.TorrentPeersHighWater)
	assert.Greater(t, tc.TorrentPeersLowWater, tc.EstablishedConnsPerTorrent, "储备水位应高于连接上限，避免储备不足前提前停要 peer")
	assert.Equal(t, downloadHandshakesTimeout, tc.HandshakesTimeout)
	assert.Zero(t, tc.StealRequestGrace, "v1.62.0 未启用重调度定时器，保持 0 避免尾部快节点抢块被拒后永久闲置")
	assert.Equal(t, downloadPieceHashers, tc.PieceHashersPerTorrent)
	require.NotNil(t, tc.DialRateLimiter)
	assert.Equal(t, downloadDialRateLimit, tc.DialRateLimiter.Limit())
	assert.Equal(t, downloadDialRateBurst, tc.DialRateLimiter.Burst())

	// 整部下载不安装边下边播专用的 requestPacer，避免单节点请求队列被压低锁死吞吐
	assert.Empty(t, tc.Callbacks.ReceivedUsefulData)
	assert.Empty(t, tc.Callbacks.SentRequest)
	assert.Nil(t, tc.Callbacks.ReadExtendedHandshake)
	assert.Nil(t, tc.Callbacks.PeerConnClosed)

	tcForward := newDownloadClientConfig(true)
	assert.False(t, tcForward.NoDefaultPortForwarding)
}

func TestDownloadFastSeederStealsFromSlowSeeder(t *testing.T) {
	f := newDownloadFixture(t)
	seedDir := t.TempDir()
	// 2 MiB 在 32 KiB/s 慢做种方下纯传输需 ~64 秒；快做种方加入后应及时抢块并在几秒内完成。
	magnet, mi, data := buildTestTorrent(t, seedDir, "MultiPeer", testFile{name: "01.mkv", size: 2 << 20})
	slowTor := startSeeder(t, seedDir, mi, func(c *torrent.ClientConfig) {
		c.KeepAliveTimeout = downloadSeederKeepAlive
		c.UploadRateLimiter = rate.NewLimiter(rate.Limit(32<<10), 16<<10)
	})
	fastTor := startDownloadSeeder(t, seedDir, mi)

	d := f.downloader()
	linkDownloadSeeder(t, slowTor, d)

	view, err := d.Add(context.Background(), DownloadRequest{Magnet: magnet})
	require.NoError(t, err)

	// 先等慢做种方连上并开始拿到元数据、进入下载中，确保慢节点已占住一批请求
	f.waitState(view.ID, store.DownloadDownloading)

	// 接入快做种方：去 pacer + StealRequestGrace=0 下应能快速抢块完成，不被慢节点拖尾
	start := time.Now()
	linkDownloadSeeder(t, fastTor, d)

	rec := f.waitState(view.ID, store.DownloadDone)
	assert.Less(t, time.Since(start), 10*time.Second, "快做种方加入后应及时抢块完成，不应被慢节点拖尾")
	got, err := os.ReadFile(filepath.Join(rec.Paths[0], "01.mkv"))
	require.NoError(t, err)
	assert.Equal(t, data["MultiPeer/01.mkv"], got)
}
