package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func intPtr(v int) *int             { return &v }
func float64Ptr(v float64) *float64 { return &v }

// fullNonZeroData 构造一个 Data 全部字段均非零值的测试夹具。
func fullNonZeroData() Data {
	return Data{
		SchemaVersion: SchemaVersion,
		Folders: []Folder{
			{ID: "f-1", Path: "/anime/a", AddedAt: 100},
		},
		Hashes: map[string]string{
			"file-1": "deadbeef",
		},
		Bindings: map[string]Binding{
			"file-1": {
				AnilistID:       154587,
				DandanAnimeID:   18430,
				BgmID:           400602,
				DandanEpisodeID: 184300001,
				Episode:         1,
				Title:           "葬送的芙莉莲",
				EpisodeTitle:    "冒险的终点",
				CoverURL:        "https://img.example/frieren.jpg",
				MatchedAt:       200,
			},
		},
		Progress: map[string]Progress{
			"file-1": {
				PositionSec:   123.5,
				DurationSec:   1420,
				UpdatedAt:     300,
				Completed:     true,
				Synced:        false,
				SyncedEpisode: 1,
				SyncHold:      SyncHold{AnilistID: 154587, Episode: 1, At: 301},
			},
		},
		Animego: AnimegoSession{
			Email:         "user@example.com",
			AccessToken:   "tok-1",
			RefreshCookie: "ref-1",
		},
		Rules: RulesConfig{
			RemoteURL:  "https://rules.example/index.json",
			LocalDir:   "/rules/local",
			Disabled:   []string{"rule-a", "rule-b"},
			LastSyncAt: 400,
		},
		SourcePlugin: SourcePluginConfig{
			Enabled:    true,
			Executable: "/opt/nagare-source",
			Root:       "/opt/sources",
		},
		Torrent: &TorrentConfig{
			Seeding:                  true,
			DisableSeedAfterDownload: true,
			Trackers:                 []string{"udp://tracker.example:6969"},
			DisableDefaultTrackers:   true,
			PortForwarding:           false,
			ListenPort:               51413,
			DownloadDir:              "/downloads",
		},
		Associations: map[string]Association{
			"cluster-1": {
				Mode:        AssociationManual,
				AnilistID:   154587,
				Title:       "葬送的芙莉莲",
				CoverURL:    "https://img.example/frieren.jpg",
				Members:     []string{"file-1", "file-2"},
				MemberCount: 2,
				SetAt:       500,
				SyncedElsewhere: []SyncedRecord{
					{AnilistID: 999, Title: "旧作品", Episodes: []int{1, 2}},
				},
			},
		},
		IdentifyAttempts: map[string]int64{
			"file-1": 600,
		},
		IdentifyGeneration: 3,
		Downloads: map[string]Download{
			"dl-1": {
				ID:          "dl-1",
				Magnet:      "magnet:?xt=urn:btih:0123456789abcdef",
				TorrentURL:  "https://example.com/a.torrent",
				Title:       "测试番剧",
				Name:        "test-anime",
				Root:        "/downloads",
				State:       DownloadDone,
				Error:       "",
				Size:        1024,
				Paths:       []string{"/downloads/ep1.mkv", "/downloads/ep2.mkv"},
				AddedAt:     700,
				CompletedAt: 750,
			},
		},
		Player: &PlayerConfig{
			Anime4K:       "hq",
			Volume:        intPtr(85),
			DanmakuHidden: true,
			Danmaku: &DanmakuConfig{
				Opacity:      intPtr(80),
				DisplayRatio: float64Ptr(0.75),
				FontSize:     intPtr(48),
				ScrollDur:    float64Ptr(11),
			},
		},
	}
}

// assertNoSharedPointers 递归校验两个同类型值中所有非 nil 指针、切片、map 均不共享底层内存地址。
func assertNoSharedPointers(t *testing.T, path string, a, b reflect.Value) {
	t.Helper()
	if !a.IsValid() || !b.IsValid() {
		return
	}
	switch a.Kind() {
	case reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return
		}
		assert.NotEqual(t, a.Pointer(), b.Pointer(), "指针字段 %s 不得共享底层对象", path)
		assertNoSharedPointers(t, "*"+path, a.Elem(), b.Elem())
	case reflect.Slice:
		if a.IsNil() || b.IsNil() {
			return
		}
		if a.Len() > 0 && b.Len() > 0 {
			assert.NotEqual(t, a.Pointer(), b.Pointer(), "切片字段 %s 不得共享底层数组", path)
		}
		for i := 0; i < min(a.Len(), b.Len()); i++ {
			assertNoSharedPointers(t, fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i))
		}
	case reflect.Map:
		if a.IsNil() || b.IsNil() {
			return
		}
		assert.NotEqual(t, a.Pointer(), b.Pointer(), "map 字段 %s 不得共享底层表", path)
		for _, k := range a.MapKeys() {
			bv := b.MapIndex(k)
			if bv.IsValid() {
				assertNoSharedPointers(t, fmt.Sprintf("%s[%v]", path, k.Interface()), a.MapIndex(k), bv)
			}
		}
	case reflect.Struct:
		typ := a.Type()
		for i := 0; i < a.NumField(); i++ {
			if !typ.Field(i).IsExported() {
				continue
			}
			assertNoSharedPointers(t, path+"."+typ.Field(i).Name, a.Field(i), b.Field(i))
		}
	}
}

// TestCloneDataDeepCopiesAllFields 利用反射校验 cloneData 覆盖 Data 的每一个导出字段，
// 且所有切片、map、指针均完成深拷贝不共享底层内存；同时校验 Snapshot 包含完整字段。
func TestCloneDataDeepCopiesAllFields(t *testing.T) {
	src := fullNonZeroData()

	// 防遗漏守卫：Data 的每个导出字段在测试夹具里都必须是非零值，
	// 未来给 Data 加字段但忘记更新 cloneData 时这里会立刻暴露。
	v := reflect.ValueOf(src)
	typ := v.Type()
	for i := 0; i < v.NumField(); i++ {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		require.False(t, v.Field(i).IsZero(), "测试夹具遗漏了 Data.%s，请同步补充 cloneData 与测试", f.Name)
	}

	cloned := cloneData(src)
	require.True(t, reflect.DeepEqual(src, cloned), "cloneData 后应与原值完全相等")
	assertNoSharedPointers(t, "Data", reflect.ValueOf(src), reflect.ValueOf(cloned))

	// 逐个修改 cloned 里的引用类型成员，原值必须纹丝不动。
	cloned.Folders[0].Path = "/tampered"
	cloned.Hashes["file-1"] = "tampered"
	cloned.Bindings["file-1"] = Binding{Title: "tampered"}
	cloned.Progress["file-1"] = Progress{PositionSec: 999}
	cloned.Rules.Disabled[0] = "tampered"
	cloned.Torrent.Trackers[0] = "udp://tampered:1"
	assoc := cloned.Associations["cluster-1"]
	assoc.Members[0] = "tampered"
	assoc.SyncedElsewhere[0].Episodes[0] = 999
	cloned.Associations["cluster-1"] = assoc
	cloned.IdentifyAttempts["file-1"] = 99999
	dl := cloned.Downloads["dl-1"]
	dl.Paths[0] = "/tampered.mkv"
	cloned.Downloads["dl-1"] = dl
	*cloned.Player.Volume = 10
	*cloned.Player.Danmaku.Opacity = 20
	*cloned.Player.Danmaku.DisplayRatio = 0.25
	*cloned.Player.Danmaku.FontSize = 36
	*cloned.Player.Danmaku.ScrollDur = 5.5

	assert.Equal(t, fullNonZeroData(), src, "修改克隆副本绝不能影响源 Data")

	// Snapshot 应复用完整 cloneData（不遗漏 Rules/SourcePlugin/Torrent/Downloads/Player）。
	s, _ := newStore(t)
	s.mu.Lock()
	s.data = fullNonZeroData()
	s.mu.Unlock()

	snap := s.Snapshot()
	require.True(t, reflect.DeepEqual(fullNonZeroData(), snap), "Snapshot 应包含 Data 全部字段")
	assertNoSharedPointers(t, "Snapshot", reflect.ValueOf(s.data), reflect.ValueOf(snap))
	*snap.Player.Volume = 0
	*snap.Player.Danmaku.Opacity = 15
	*snap.Player.Danmaku.DisplayRatio = 0.5
	*snap.Player.Danmaku.FontSize = 64
	*snap.Player.Danmaku.ScrollDur = 18
	snap.Torrent.Trackers[0] = "udp://tampered:2"
	snap.Rules.Disabled[0] = "tampered"
	pc := s.PlayerConfig()
	assert.Equal(t, 85, *pc.Volume)
	require.NotNil(t, pc.Danmaku)
	assert.Equal(t, 80, *pc.Danmaku.Opacity)
	assert.Equal(t, 0.75, *pc.Danmaku.DisplayRatio)
	assert.Equal(t, 48, *pc.Danmaku.FontSize)
	assert.Equal(t, 11.0, *pc.Danmaku.ScrollDur)
	assert.Equal(t, "udp://tracker.example:6969", s.TorrentConfig().Trackers[0])
	assert.Equal(t, "rule-a", s.RulesConfig().Disabled[0])
}

// TestPlayerConfigVolumeIsDeepCopied 校验 PlayerConfig 的 Volume 指针读写隔离。
func TestPlayerConfigVolumeIsDeepCopied(t *testing.T) {
	s, _ := newStore(t)
	got, err := s.UpdatePlayerConfig(func(c *PlayerConfig) {
		v := 70
		c.Volume = &v
	})
	require.NoError(t, err)
	require.NotNil(t, got.Volume)
	*got.Volume = 10

	read := s.PlayerConfig()
	require.NotNil(t, read.Volume)
	assert.Equal(t, 70, *read.Volume, "修改 UpdatePlayerConfig 返回值指针不能污染内部状态")

	*read.Volume = 20
	readAgain := s.PlayerConfig()
	require.NotNil(t, readAgain.Volume)
	assert.Equal(t, 70, *readAgain.Volume, "修改 PlayerConfig 返回值指针不能污染内部状态")
}

// TestPlayerConfigDanmakuDeepCopyAndJSON 校验 DanmakuConfig 的指针读写隔离、
// JSON 往返持久化（含缺省字段省略）以及旧版无 danmaku 字段状态文件的向后兼容。
func TestPlayerConfigDanmakuDeepCopyAndJSON(t *testing.T) {
	s, path := newStore(t)
	got, err := s.UpdatePlayerConfig(func(c *PlayerConfig) {
		c.Danmaku = &DanmakuConfig{
			Opacity:      intPtr(75),
			DisplayRatio: float64Ptr(0.5),
			FontSize:     intPtr(56),
			ScrollDur:    float64Ptr(8.5),
		}
	})
	require.NoError(t, err)
	require.NotNil(t, got.Danmaku)

	// 修改 UpdatePlayerConfig 返回值里的全部指针字段，不得污染内部状态。
	*got.Danmaku.Opacity = 10
	*got.Danmaku.DisplayRatio = 0.25
	*got.Danmaku.FontSize = 36
	*got.Danmaku.ScrollDur = 18
	got.Danmaku = nil

	read := s.PlayerConfig()
	require.NotNil(t, read.Danmaku)
	assert.Equal(t, 75, *read.Danmaku.Opacity)
	assert.Equal(t, 0.5, *read.Danmaku.DisplayRatio)
	assert.Equal(t, 56, *read.Danmaku.FontSize)
	assert.Equal(t, 8.5, *read.Danmaku.ScrollDur)

	// 修改 PlayerConfig() 返回值里的指针字段，同样不得污染内部状态。
	*read.Danmaku.Opacity = 99
	*read.Danmaku.DisplayRatio = 0.95
	*read.Danmaku.FontSize = 64
	*read.Danmaku.ScrollDur = 5.5

	readAgain := s.PlayerConfig()
	require.NotNil(t, readAgain.Danmaku)
	assert.Equal(t, 75, *readAgain.Danmaku.Opacity)
	assert.Equal(t, 0.5, *readAgain.Danmaku.DisplayRatio)
	assert.Equal(t, 56, *readAgain.Danmaku.FontSize)
	assert.Equal(t, 8.5, *readAgain.Danmaku.ScrollDur)

	// 落盘后重新打开：所有 DanmakuConfig 字段与 JSON 键完整往返。
	reopened, err := Open(path)
	require.NoError(t, err)
	reCfg := reopened.PlayerConfig()
	require.NotNil(t, reCfg.Danmaku)
	assert.Equal(t, 75, *reCfg.Danmaku.Opacity)
	assert.Equal(t, 0.5, *reCfg.Danmaku.DisplayRatio)
	assert.Equal(t, 56, *reCfg.Danmaku.FontSize)
	assert.Equal(t, 8.5, *reCfg.Danmaku.ScrollDur)

	// 部分字段为 nil 时，未设置项在 JSON 中省略、重开后仍为 nil。
	_, err = reopened.UpdatePlayerConfig(func(c *PlayerConfig) {
		c.Danmaku = &DanmakuConfig{Opacity: intPtr(60)}
	})
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	playerObj := doc["player"].(map[string]any)
	danmakuObj := playerObj["danmaku"].(map[string]any)
	assert.Equal(t, float64(60), danmakuObj["opacity"])
	assert.NotContains(t, danmakuObj, "displayRatio")
	assert.NotContains(t, danmakuObj, "fontSize")
	assert.NotContains(t, danmakuObj, "scrollDur")

	// 重置为 nil 后，player.danmaku 键在 JSON 中省略。
	_, err = reopened.UpdatePlayerConfig(func(c *PlayerConfig) {
		c.Danmaku = nil
	})
	require.NoError(t, err)
	raw, err = os.ReadFile(path)
	require.NoError(t, err)
	doc = nil
	require.NoError(t, json.Unmarshal(raw, &doc))
	playerObj = doc["player"].(map[string]any)
	assert.NotContains(t, playerObj, "danmaku")

	// 向后兼容：打开不含 player.danmaku 与 binding.dandanAnimeId/bgmId 的 v2 旧状态文件。
	legacyDir := t.TempDir()
	legacyPath := filepath.Join(legacyDir, "state.json")
	legacyJSON := `{
		"schemaVersion": 2,
		"folders": [],
		"hashes": {},
		"bindings": {
			"f1": {"anilistId": 154587, "dandanEpisodeId": 184300001, "episode": 1, "title": "芙莉莲", "matchedAt": 100}
		},
		"progress": {},
		"associations": {},
		"player": {"anime4k": "fast", "volume": 80, "danmakuHidden": true}
	}`
	require.NoError(t, os.WriteFile(legacyPath, []byte(legacyJSON), 0o600))

	legacyStore, err := Open(legacyPath)
	require.NoError(t, err)
	assert.Equal(t, SchemaVersion, legacyStore.Snapshot().SchemaVersion)
	lpc := legacyStore.PlayerConfig()
	assert.Equal(t, "fast", lpc.Anime4K)
	require.NotNil(t, lpc.Volume)
	assert.Equal(t, 80, *lpc.Volume)
	assert.True(t, lpc.DanmakuHidden)
	assert.Nil(t, lpc.Danmaku, "旧文件缺席 danmaku 时应保持 nil")
	lb, ok := legacyStore.Binding("f1")
	require.True(t, ok)
	assert.Equal(t, int64(0), lb.DandanAnimeID)
	assert.Equal(t, 0, lb.BgmID)

	// 纯追加可选字段不触发 schema 升级备份。
	entries, err := os.ReadDir(legacyDir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

// TestBlockedSaveDoesNotBlockReadsOrExposeDirtyState 通过故障注入把写盘阻塞在通道上，
// 验证期间并发读操作不会被写盘阻塞、且绝不读到尚未落盘的新值；释放落盘成功后立即读到新值。
func TestBlockedSaveDoesNotBlockReadsOrExposeDirtyState(t *testing.T) {
	s, path := newStore(t)
	require.NoError(t, s.SetBinding("ep1", Binding{AnilistID: 100, Episode: 1, Title: "旧标题", CoverURL: "https://img/old.jpg"}))
	require.NoError(t, s.SetProgress("ep1", Progress{Completed: true, Synced: false, UpdatedAt: 10}))
	require.NoError(t, s.PutDownload(Download{ID: "d1", Title: "旧任务", State: DownloadDownloading, AddedAt: 1}))
	_, err := s.UpdatePlayerConfig(func(c *PlayerConfig) { c.Anime4K = "fast"; c.Volume = intPtr(60) })
	require.NoError(t, err)

	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	s.saveFn = func(d Data) error {
		close(saveStarted)
		<-releaseSave
		return s.saveToDisk(d)
	}

	writeDone := make(chan error, 1)
	go func() {
		writeDone <- s.SetBinding("ep1", Binding{AnilistID: 200, Episode: 2, Title: "新标题", CoverURL: "https://img/new.jpg"})
	}()

	select {
	case <-saveStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("等待写盘进入阻塞点超时")
	}

	// 写盘被阻塞期间，并发启动多路读操作：必须快速完成且只读到已落盘的旧值（零脏读）。
	readersDone := make(chan struct{})
	go func() {
		defer close(readersDone)
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				b, ok := s.Binding("ep1")
				assert.True(t, ok)
				assert.Equal(t, 100, b.AnilistID, "写盘完成前绝不能读到未落盘的新值")
				assert.Equal(t, "旧标题", b.Title)

				snap := s.Snapshot()
				assert.Equal(t, 100, snap.Bindings["ep1"].AnilistID)

				assert.Equal(t, []string{"https://img/old.jpg"}, s.CoverURLs())

				p, ok := s.Progress("ep1")
				assert.True(t, ok)
				assert.Equal(t, int64(10), p.UpdatedAt)
				assert.Len(t, s.PendingSyncs(0), 1)

				dl, ok := s.Download("d1")
				assert.True(t, ok)
				assert.Equal(t, "旧任务", dl.Title)
				assert.Len(t, s.Downloads(), 1)

				pc := s.PlayerConfig()
				assert.Equal(t, "fast", pc.Anime4K)
				assert.Equal(t, 60, *pc.Volume)
			}()
		}
		wg.Wait()
	}()

	select {
	case <-readersDone:
	case <-time.After(2 * time.Second):
		t.Fatal("写盘阻塞期间并发读被锁住")
	}

	// 放行写盘并确认落盘成功后立即可见新值。
	close(releaseSave)
	select {
	case err := <-writeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("放行写盘后写操作未完成")
	}

	b, ok := s.Binding("ep1")
	require.True(t, ok)
	assert.Equal(t, 200, b.AnilistID)
	assert.Equal(t, "新标题", b.Title)
	assert.Equal(t, []string{"https://img/new.jpg"}, s.CoverURLs())

	reopened, err := Open(path)
	require.NoError(t, err)
	rb, ok := reopened.Binding("ep1")
	require.True(t, ok)
	assert.Equal(t, 200, rb.AnilistID)
}

// TestFailedSaveLeavesMemoryAndDiskConsistentWithoutDirtyReads 校验各类写操作在落盘失败时：
// 写盘卡顿期间与失败返回后均零脏读，内存态与磁盘态完全一致（含 RemoveFolder 不破坏旧切片）。
func TestFailedSaveLeavesMemoryAndDiskConsistentWithoutDirtyReads(t *testing.T) {
	s, path := newStore(t)
	f1, err := s.AddFolder("/anime/one")
	require.NoError(t, err)
	_, err = s.AddFolder("/anime/two")
	require.NoError(t, err)
	require.NoError(t, s.SetBinding("ep1", Binding{AnilistID: 111, Episode: 1, Title: "甲"}))
	require.NoError(t, s.SetProgress("ep1", Progress{Completed: true, Synced: true, UpdatedAt: 10}))
	require.NoError(t, s.PutDownload(Download{ID: "d1", Title: "旧任务", State: DownloadDownloading, AddedAt: 1}))
	_, err = s.UpdateTorrentConfig(func(c *TorrentConfig) { c.ListenPort = 50000 })
	require.NoError(t, err)
	_, err = s.UpdatePlayerConfig(func(c *PlayerConfig) { c.Anime4K = "fast"; c.Volume = intPtr(50) })
	require.NoError(t, err)

	baseline := s.Snapshot()
	diskErr := errors.New("injected disk failure")

	// 先验证卡住后失败的并发窗口同样零脏读。
	saveStarted := make(chan struct{})
	releaseSave := make(chan struct{})
	s.saveFn = func(Data) error {
		close(saveStarted)
		<-releaseSave
		return diskErr
	}
	writeErr := make(chan error, 1)
	go func() {
		_, err := s.RemoveFolder(f1.ID)
		writeErr <- err
	}()
	<-saveStarted
	assert.Len(t, s.Snapshot().Folders, 2, "写盘未完成前不得看到目录被删")
	close(releaseSave)
	require.ErrorIs(t, <-writeErr, diskErr)
	assert.Equal(t, baseline.Folders, s.Snapshot().Folders, "RemoveFolder 失败后 Folders 必须完好无损")

	// 其余所有写方法注入失败，内存必须完全保持 baseline。
	s.saveFn = func(Data) error { return diskErr }

	_, err = s.AddFolder("/anime/three")
	require.ErrorIs(t, err, diskErr)
	require.ErrorIs(t, s.SetHash("ep1", "bad"), diskErr)
	require.ErrorIs(t, s.SetBinding("ep1", Binding{AnilistID: 999}), diskErr)
	require.ErrorIs(t, s.SetProgress("ep1", Progress{PositionSec: 999}), diskErr)
	require.ErrorIs(t, s.SetAnimegoSession(AnimegoSession{Email: "bad@example.com"}), diskErr)
	require.ErrorIs(t, s.SetRulesConfig(RulesConfig{RemoteURL: "https://bad"}), diskErr)
	require.ErrorIs(t, s.UpdateRulesConfig(func(c *RulesConfig) { c.Disabled = []string{"x"} }), diskErr)
	require.ErrorIs(t, s.SetSourcePluginConfig(SourcePluginConfig{Enabled: true}), diskErr)
	_, err = s.UpdateTorrentConfig(func(c *TorrentConfig) { c.ListenPort = 12345 })
	require.ErrorIs(t, err, diskErr)
	_, err = s.ApplyAssociation("k1", &Association{Mode: AssociationManual, AnilistID: 222}, []string{"ep1"})
	require.ErrorIs(t, err, diskErr)
	require.ErrorIs(t, s.RecordIdentifyAttempt("ep1", "h", 99), diskErr)
	_, err = s.SaveIdentified("k1", "ep2", "h2", 99, Binding{AnilistID: 333})
	require.ErrorIs(t, err, diskErr)
	require.ErrorIs(t, s.ResetIdentifyAttemptsIfStale(5), diskErr)
	require.ErrorIs(t, s.PutDownload(Download{ID: "d2", Title: "新任务"}), diskErr)
	_, err = s.UpdateDownload("d1", func(d *Download) { d.State = DownloadDone })
	require.ErrorIs(t, err, diskErr)
	_, err = s.DeleteDownload("d1")
	require.ErrorIs(t, err, diskErr)
	_, err = s.UpdatePlayerConfig(func(c *PlayerConfig) { c.Anime4K = "hq"; c.Volume = intPtr(99) })
	require.ErrorIs(t, err, diskErr)

	assert.Equal(t, baseline, s.Snapshot(), "所有写操作落盘失败后内存状态应与基线完全一致")

	reopened, err := Open(path)
	require.NoError(t, err)
	assert.Equal(t, baseline, reopened.Snapshot(), "内存态与磁盘态必须完全一致")
}

// TestConcurrentWritersAndReadersNoLostUpdates 在 -race 下并发混合多写者与多读者，
// 校验 writeMu 串行化不丢更新、读操作无数据竞争，且落盘结果与内存快照完全一致。
func TestConcurrentWritersAndReadersNoLostUpdates(t *testing.T) {
	s, path := newStore(t)

	const (
		writers = 6
		iters   = 10
	)

	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	for range 4 {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
					snap := s.Snapshot()
					_ = len(snap.Bindings)
					_ = s.CoverURLs()
					_ = s.PendingSyncs(0)
					_ = s.Downloads()
					_ = s.PlayerConfig()
					_ = s.RulesConfig()
					_ = s.TorrentConfig()
				}
			}
		}()
	}

	var writerWG sync.WaitGroup
	errCh := make(chan error, writers*iters*4)
	for w := range writers {
		writerWG.Add(1)
		go func(w int) {
			defer writerWG.Done()
			for i := range iters {
				key := fmt.Sprintf("w%d-i%d", w, i)
				if err := s.SetBinding(key, Binding{
					AnilistID: w*100 + i + 1,
					Episode:   i + 1,
					CoverURL:  fmt.Sprintf("https://img/%s.jpg", key),
				}); err != nil {
					errCh <- err
					return
				}
				if err := s.SetProgress(key, Progress{
					PositionSec: float64(i * 10),
					Completed:   true,
					UpdatedAt:   int64(w*100 + i + 1),
				}); err != nil {
					errCh <- err
					return
				}
				if err := s.UpdateRulesConfig(func(c *RulesConfig) {
					c.Disabled = append(c.Disabled, key)
				}); err != nil {
					errCh <- err
					return
				}
				if err := s.PutDownload(Download{
					ID:      key,
					Title:   key,
					State:   DownloadDownloading,
					Paths:   []string{"/" + key},
					AddedAt: int64(w*100 + i + 1),
				}); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()
	close(errCh)

	for err := range errCh {
		require.NoError(t, err)
	}

	snap := s.Snapshot()
	assert.Len(t, snap.Bindings, writers*iters, "并发 SetBinding 不应丢失更新")
	assert.Len(t, snap.Progress, writers*iters, "并发 SetProgress 不应丢失更新")
	assert.Len(t, snap.Rules.Disabled, writers*iters, "并发 UpdateRulesConfig 不应丢失更新")
	assert.Len(t, snap.Downloads, writers*iters, "并发 PutDownload 不应丢失更新")

	reopened, err := Open(path)
	require.NoError(t, err)
	assert.Equal(t, snap, reopened.Snapshot(), "最终落盘文件应与内存状态完全一致")
}
