package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/store"
)

func writeFakeVideo(t *testing.T, root, rel string, extra int) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o755))
	require.NoError(t, os.WriteFile(abs, make([]byte, 1<<20+extra), 0o644))
}

// 多目录同标题簇：第一季文件夹与根目录续作散文件（"Show - 16"）归一化标题相同，
// 后台识别逐目录探测后认出两部不同作品，视图、ClusterFiles 与 GroupEpisodes 自动拆开。
func TestIdentifySplitsMultiFolderClusterOnDifferentWorks(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "Show/[Sub] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "Show/[Sub] Show - 02 [1080p].mkv", 2)
	writeFakeVideo(t, dir, "[Sub] Show - 16 [1080p].mkv", 16)

	env := newIdentifyEnv(t, dir)
	// 识别前两处在同一簇
	require.Len(t, env.lib.View().Clusters, 1)

	env.matcher.results["Show - 01"] = workMatch(101, "某番 第一季", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["Show - 16"] = workMatch(202, "某番 第二季", "https://s4.anilist.co/s2.jpg", 16)

	assert.Zero(t, env.pass())
	assert.Equal(t, 2, env.matcher.callCount(), "两个目录各问一次")

	view := env.lib.View()
	require.Len(t, view.Clusters, 2, "目录识别到不同作品后拆成两个独立簇")

	byWork := map[int]ViewCluster{}
	for _, c := range view.Clusters {
		require.NotNil(t, c.Matched)
		byWork[c.Matched.AnilistID] = c
	}
	require.Contains(t, byWork, 101)
	require.Contains(t, byWork, 202)
	assert.Equal(t, 2, byWork[101].EpisodeCount)
	assert.Equal(t, 1, byWork[202].EpisodeCount)
	assert.NotEqual(t, byWork[101].ClusterKey, byWork[202].ClusterKey)
	assert.NotContains(t, byWork[202].ClusterKey, "#", "拆出的键不能含 URL 片段符 #")

	// ClusterFiles 和 GroupEpisodes 同样按拆分后的簇返回，互不污染
	ep1ID := env.fileID(t, "Show - 01")
	ep16ID := env.fileID(t, "Show - 16")
	assert.Equal(t, []int{1, 2}, env.lib.GroupEpisodes(ep1ID))
	assert.Equal(t, []int{16}, env.lib.GroupEpisodes(ep16ID))
	filesS1, ok := env.lib.ClusterFiles(byWork[101].ClusterKey)
	require.True(t, ok)
	assert.Len(t, filesS1, 2)
	filesS2, ok := env.lib.ClusterFiles(byWork[202].ClusterKey)
	require.True(t, ok)
	assert.Equal(t, []string{ep16ID}, filesS2)

	// 再跑一轮不再发任何请求
	env.pass()
	assert.Equal(t, 2, env.matcher.callCount())
}

// 根目录多个散文件合算作一个逻辑目录：只向匹配接口问一次，拆分后整批留在同一个子簇。
func TestIdentifyCountsLooseRootFilesAsOneFolder(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "Show/[Sub] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[Sub] Show - 16 [1080p].mkv", 16)
	writeFakeVideo(t, dir, "[Sub] Show - 17 [1080p].mkv", 17)

	env := newIdentifyEnv(t, dir)
	env.matcher.results["Show - 01"] = workMatch(101, "某番 第一季", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["Show - 16"] = workMatch(202, "某番 第二季", "https://s4.anilist.co/s2.jpg", 16)
	env.matcher.results["Show - 17"] = workMatch(202, "某番 第二季", "https://s4.anilist.co/s2.jpg", 17)

	env.pass()
	assert.Equal(t, 2, env.matcher.callCount(), "根目录两集只问一次，加上子目录一共两次")

	view := env.lib.View()
	require.Len(t, view.Clusters, 2)
	assert.Equal(t, []int{16, 17}, env.lib.GroupEpisodes(env.fileID(t, "Show - 16")))
	assert.Equal(t, []int{16, 17}, env.lib.GroupEpisodes(env.fileID(t, "Show - 17")))
}

// 锚点目录已经认出过、后来根目录新来续作文件：只问新目录，不重问已认出的目录。
func TestIdentifySkipsAlreadyBoundFolderAndSplitsNewSequel(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "Show/[Sub] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[Sub] Show - 16 [1080p].mkv", 16)

	env := newIdentifyEnv(t, dir)
	ep1ID := env.fileID(t, "Show - 01")
	require.NoError(t, env.store.SetBinding(ep1ID, store.Binding{
		AnilistID: 101, Episode: 1, Title: "某番 第一季", CoverURL: "https://s4.anilist.co/s1.jpg", MatchedAt: 1,
	}))
	env.matcher.results["Show - 16"] = workMatch(202, "某番 第二季", "https://s4.anilist.co/s2.jpg", 16)

	env.pass()
	assert.Equal(t, []string{"[Sub] Show - 16 [1080p].mkv"}, env.matcher.fileNames(), "已绑定目录不再请求")
	assert.Len(t, env.lib.View().Clusters, 2)
}

// 两个目录识别到同一部作品，或第二个目录没匹配到：不拆出多余卡片。
func TestIdentifyDoesNotSplitSameWorkOrUnmatchedFolder(t *testing.T) {
	t.Run("同作品不拆", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 01 [1080p].mkv", 1)
		writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 01 [1080p].mkv", 2)

		env := newIdentifyEnv(t, dir)
		env.matcher.results["Show"] = workMatch(101, "某番", "https://s4.anilist.co/s1.jpg", 1)

		env.pass()
		assert.Equal(t, 2, env.matcher.callCount())
		assert.Len(t, env.lib.View().Clusters, 1)
	})

	t.Run("无回答不拆", func(t *testing.T) {
		dir := t.TempDir()
		writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 01 [1080p].mkv", 1)
		writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 01 [1080p].mkv", 2)

		env := newIdentifyEnv(t, dir)
		env.matcher.results["[SubA] Show"] = workMatch(101, "某番", "https://s4.anilist.co/s1.jpg", 1)

		env.pass()
		assert.Len(t, env.lib.View().Clusters, 1, "未索引目录留在原簇，不拆成未绑定卡片")
	})
}

// 纯特典目录（SP / NCOP）永远不被探测，也不从所属番剧里拆出去（哪怕特典本身被匹配到别的条目）。
func TestIdentifyNeverProbesOrSplitsSpecialsFolder(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "[Sub] Show/[Sub] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[Sub] Show/SPs/[Sub] Show SP01 [1080p].mkv", 2)

	env := newIdentifyEnv(t, dir)
	require.Len(t, env.lib.View().Clusters, 1, "前提：正片与特典子目录归一化后在同一簇")

	env.matcher.results["Show - 01"] = workMatch(101, "某番", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["SP01"] = workMatch(999, "某番特典", "https://s4.anilist.co/sp.jpg", 1)

	env.pass()
	assert.Equal(t, []string{"[Sub] Show - 01 [1080p].mkv"}, env.matcher.fileNames())
	assert.Len(t, env.lib.View().Clusters, 1)

	// 即使播放特典时产生了一条指向别的 AniList ID 的绑定，也不拆离所属番剧
	spID := env.fileID(t, "SP01")
	require.NoError(t, env.store.SetBinding(spID, store.Binding{
		AnilistID: 999, Episode: 1, Title: "某番特典", MatchedAt: 1,
	}))
	assert.Len(t, env.lib.View().Clusters, 1)
}

// 拆出的子簇改手动关联（作废旧自动绑定，或设为 none）后仍保持拆分，重扫也不丢关联。
func TestManualAssociationOnSplitClusterPersistsAcrossRescan(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "Show/[Sub] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[Sub] Show - 16 [1080p].mkv", 16)

	env := newIdentifyEnv(t, dir)
	env.matcher.results["Show - 01"] = workMatch(101, "某番 第一季", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["Show - 16"] = workMatch(202, "某番 第二季", "https://s4.anilist.co/s2.jpg", 16)
	env.pass()

	var splitKey string
	ep1ID := env.fileID(t, "Show - 01")
	ep16ID := env.fileID(t, "Show - 16")
	for _, c := range env.lib.View().Clusters {
		if c.Matched != nil && c.Matched.AnilistID == 101 {
			splitKey = c.ClusterKey
		}
	}
	require.NotEmpty(t, splitKey)

	// 把拆出的第一季改手动关联到 303（ApplyAssociation 会删掉它原来的 101 绑定）
	files, ok := env.lib.ClusterFiles(splitKey)
	require.True(t, ok)
	_, err := env.store.ApplyAssociation(splitKey, &store.Association{
		Mode: store.AssociationManual, AnilistID: 303, Title: "用户认定",
		Members: files, MemberCount: len(files), SetAt: 100,
	}, files)
	require.NoError(t, err)

	// 即使旧绑定已被删，仍保持两个独立簇，AssociationFor 准确命中
	assert.Len(t, env.lib.View().Clusters, 2)
	a, hasAssoc := env.lib.AssociationFor(ep1ID)
	require.True(t, hasAssoc)
	assert.Equal(t, 303, a.AnilistID)
	_, rootAssoc := env.lib.AssociationFor(ep16ID)
	assert.False(t, rootAssoc)

	// 重扫后手动关联依然保留在 splitKey 上
	env.lib.Rescan()
	a, hasAssoc = env.lib.AssociationFor(ep1ID)
	require.True(t, hasAssoc)
	assert.Equal(t, 303, a.AnilistID)
	assert.Len(t, env.lib.View().Clusters, 2)
}

// 同一文件的两份完全相同的副本放在不同目录且拆分时，拆分前去重，不会出现在两个子簇里。
func TestSplitDeduplicatesIdenticalCopiesAcrossFolders(t *testing.T) {
	dir := t.TempDir()
	// 两个目录各自有一个不同的正片，外加一份一模一样的副本（同名、同大小、同 mtime）
	writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 16 [1080p].mkv", 16)
	dupA := filepath.Join(dir, "[SubA] Show", "[Dup] Show - 05 [1080p].mkv")
	dupB := filepath.Join(dir, "[SubB] Show", "[Dup] Show - 05 [1080p].mkv")
	payload := make([]byte, 1<<20+5)
	require.NoError(t, os.WriteFile(dupA, payload, 0o644))
	require.NoError(t, os.WriteFile(dupB, payload, 0o644))
	fixed := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(dupA, fixed, fixed))
	require.NoError(t, os.Chtimes(dupB, fixed, fixed))

	env := newIdentifyEnv(t, dir)
	env.matcher.results["[SubA] Show - 01"] = workMatch(101, "第一季", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["[SubB] Show - 16"] = workMatch(202, "第二季", "https://s4.anilist.co/s2.jpg", 16)
	env.pass()

	view := env.lib.View()
	require.Len(t, view.Clusters, 2)
	dupCount := 0
	for _, c := range view.Clusters {
		for _, g := range c.Groups {
			for _, it := range g.Items {
				if it.FileName == "[Dup] Show - 05 [1080p].mkv" {
					dupCount++
				}
			}
		}
	}
	assert.Equal(t, 1, dupCount, "相同副本只保留一份，不能落进两个子簇")
}

// #281：后台识别带季号关键词（Kusuriya - S03E08 → "Kusuriya Season 3"）；
// #284：括号里的年份不被当成集号（Movie [2026] → 绑定集号 0，不写 2026）。
func TestIdentifySendsSeasonKeywordAndSkipsBracketedYear(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "[Judas] Kusuriya - S03E08.mkv", 1)
	writeFakeVideo(t, dir, "[heibaiSub] Boku no Kokoro no Yabai Yatsu Movie [2026] [1080P].mp4", 2)

	env := newIdentifyEnv(t, dir)
	env.matcher.results["Kusuriya"] = workMatch(300, "药屋少女的呢喃 第三季", "https://s4.anilist.co/k3.jpg", 8)
	env.matcher.results["Yabai Yatsu"] = workMatch(400, "我心里危险的东西 剧场版", "https://s4.anilist.co/m.jpg", 1)

	env.pass()

	var kusuriyaKw string
	var movieEp int
	for _, call := range env.matcher.calls {
		if call.FileName == "[Judas] Kusuriya - S03E08.mkv" {
			kusuriyaKw = call.Keyword
		}
		if call.FileName == "[heibaiSub] Boku no Kokoro no Yabai Yatsu Movie [2026] [1080P].mp4" {
			movieEp = call.Episode
		}
	}
	assert.Equal(t, "Kusuriya Season 3", kusuriyaKw)
	assert.Equal(t, 1, movieEp, "无集号电影向匹配接口按第 1 集问，不发 2026")

	b, ok := env.store.Binding(env.fileID(t, "Yabai Yatsu"))
	require.True(t, ok)
	assert.Equal(t, 400, b.AnilistID)
	assert.Zero(t, b.Episode, "无集号电影落盘集号为 0，不会把 2026 当成已看集号")
}

// 回归 1：store 里已有外接盘暂不可见的 baseKey~1 手动关联时，新拆出的目录分配 baseKey~2，
// 绝不抢占并覆写 baseKey~1。
func TestSplitDoesNotStealReservedKeyOfRemovedFolder(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[SubC] Show/[SubC] Show - 01 [1080p].mkv", 3)

	env := newIdentifyEnv(t, dir)
	baseKey := env.lib.View().Clusters[0].ClusterKey
	reservedKey := baseKey + "~1"

	// 模拟外接盘上曾经拆出并手动关联的 baseKey~1（当前不在盘上）
	require.NoError(t, env.store.UpdateAssociations(func(all map[string]store.Association) bool {
		all[reservedKey] = store.Association{
			Mode: store.AssociationManual, AnilistID: 202, Title: "外接盘上的第二季",
			Members: []string{"unplugged-ep1|1|1"}, MemberCount: 1, SetAt: 50,
		}
		return true
	}))

	env.matcher.results["[SubA] Show"] = workMatch(101, "第一季", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["[SubC] Show"] = workMatch(303, "第三季", "https://s4.anilist.co/s3.jpg", 1)
	env.pass()
	env.lib.Rescan()

	view := env.lib.View()
	require.Len(t, view.Clusters, 2)
	for _, c := range view.Clusters {
		assert.NotEqual(t, reservedKey, c.ClusterKey, "新拆出的第三季不能抢占外接盘保留的 baseKey~1")
	}
	// 外接盘保留的关联原封不动
	saved, ok := env.store.Association(reservedKey)
	require.True(t, ok)
	assert.Equal(t, 202, saved.AnilistID)
	assert.Equal(t, []string{"unplugged-ep1|1|1"}, saved.Members)
}

// 回归 2：原 baseKey 所在目录被移除后，剩下的目录（原本在 baseKey~1）不能被已移除目录的 baseKey 关联覆盖。
func TestRemovingBaseFolderKeepsRemainingSplitFolderAssociation(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 01 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 16 [1080p].mkv", 16)

	env := newIdentifyEnv(t, dir)
	env.matcher.results["[SubA] Show"] = workMatch(101, "第一季", "https://s4.anilist.co/s1.jpg", 1)
	env.matcher.results["[SubB] Show"] = workMatch(202, "第二季", "https://s4.anilist.co/s2.jpg", 16)
	env.pass()

	var keyA, keyB string
	for _, c := range env.lib.View().Clusters {
		if c.Matched.AnilistID == 101 {
			keyA = c.ClusterKey
		} else if c.Matched.AnilistID == 202 {
			keyB = c.ClusterKey
		}
	}
	require.NotEmpty(t, keyA)
	require.NotEmpty(t, keyB)
	require.NotEqual(t, keyA, keyB)

	filesA, ok := env.lib.ClusterFiles(keyA)
	require.True(t, ok)
	filesB, ok := env.lib.ClusterFiles(keyB)
	require.True(t, ok)
	_, err := env.store.ApplyAssociation(keyA, &store.Association{
		Mode: store.AssociationManual, AnilistID: 101, Title: "第一季",
		Members: filesA, MemberCount: len(filesA), SetAt: 100,
	}, filesA)
	require.NoError(t, err)
	_, err = env.store.ApplyAssociation(keyB, &store.Association{
		Mode: store.AssociationManual, AnilistID: 202, Title: "第二季",
		Members: filesB, MemberCount: len(filesB), SetAt: 100,
	}, filesB)
	require.NoError(t, err)

	// 移除第一季目录后重扫，只剩第二季目录
	require.NoError(t, os.RemoveAll(filepath.Join(dir, "[SubA] Show")))
	env.lib.Rescan()

	view := env.lib.View()
	require.Len(t, view.Clusters, 1)
	assert.Equal(t, keyB, view.Clusters[0].ClusterKey, "剩余目录保留自己的拆分键")
	require.NotNil(t, view.Clusters[0].Association)
	assert.Equal(t, 202, view.Clusters[0].Association.AnilistID, "不能错继承已移除目录的 101 关联")

	// 第一季的原关联原样保留在 store 中（等待磁盘插回），成员未被覆盖
	savedA, ok := env.store.Association(keyA)
	require.True(t, ok)
	assert.Equal(t, filesA, savedA.Members)
}

// 回归 3：已有 baseKey 手动关联的目录遇上新加入且文件数更多的未识别目录时，
// 重扫不能把新目录吞并进旧关联，后台识别仍会探测新目录。
func TestNewLargerUnidentifiedFolderDoesNotPolluteExistingBaseAssociation(t *testing.T) {
	for _, mode := range []string{store.AssociationManual, store.AssociationNone} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 01 [1080p].mkv", 1)
			writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 02 [1080p].mkv", 2)

			env := newIdentifyEnv(t, dir)
			baseKey := env.lib.View().Clusters[0].ClusterKey
			filesA, ok := env.lib.ClusterFiles(baseKey)
			require.True(t, ok)
			assoc := &store.Association{
				Mode: mode, Members: filesA, MemberCount: len(filesA), SetAt: 100,
			}
			if mode == store.AssociationManual {
				assoc.AnilistID, assoc.Title = 101, "第一季"
			}
			_, err := env.store.ApplyAssociation(baseKey, assoc, filesA)
			require.NoError(t, err)

			// 新增一个文件数更多的同标题目录（排序靠前会抢走代表集位置）并重扫
			writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 13 [1080p].mkv", 13)
			writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 14 [1080p].mkv", 14)
			writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 15 [1080p].mkv", 15)
			env.lib.Rescan()

			// 原关联成员未被新目录污染
			savedA, ok := env.store.Association(baseKey)
			require.True(t, ok)
			assert.Equal(t, filesA, savedA.Members, "新目录不能被吞并进已有手动关联")

			// 后台识别能正常探测新目录，不探测已有手动关联的旧目录
			env.matcher.results["[SubB] Show - 13"] = workMatch(202, "第二季", "https://s4.anilist.co/s2.jpg", 13)
			env.pass()
			assert.Equal(t, []string{"[SubB] Show - 13 [1080p].mkv"}, env.matcher.fileNames())

			view := env.lib.View()
			require.Len(t, view.Clusters, 2)
		})
	}
}

// 回归 4：多目录同标题簇拆成两部作品后，播放器「上一集 / 下一集」不会跨作品切集。
func TestEpisodeNeighborDoesNotCrossSplitWorks(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "Show/[Sub] Show - 11 [1080p].mkv", 11)
	writeFakeVideo(t, dir, "Show/[Sub] Show - 12 [1080p].mkv", 12)
	writeFakeVideo(t, dir, "[Sub] Show - 13 [1080p].mkv", 13)

	env := newIdentifyEnv(t, dir)
	env.matcher.results["Show - 11"] = workMatch(101, "第一季", "https://s4.anilist.co/s1.jpg", 11)
	env.matcher.results["Show - 13"] = workMatch(202, "第二季", "https://s4.anilist.co/s2.jpg", 13)
	env.pass()
	require.Len(t, env.lib.View().Clusters, 2)

	ep11 := env.fileID(t, "Show - 11")
	ep12 := env.fileID(t, "Show - 12")
	ep13 := env.fileID(t, "Show - 13")

	// 第一季内 11 → 12 正常切集，但 12 后面不能跨到已拆出的第二季 13
	next, _, ok := env.lib.EpisodeNeighbor(ep11, 1)
	require.True(t, ok)
	assert.Equal(t, ep12, next.FileID)
	_, _, ok = env.lib.EpisodeNeighbor(ep12, 1)
	assert.False(t, ok, "第一季第 12 集后面不能切到已拆出的第二季第 13 集")
	_, _, ok = env.lib.EpisodeNeighbor(ep13, -1)
	assert.False(t, ok, "第二季第 13 集前面不能切回第一季第 12 集")
}

// 回归 5：多目录簇里全部目录都只有第 0 集（00.mkv）时，不静默跳过识别。
func TestIdentifyEpisodeZeroOnlyMultiFolderCluster(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "[SubA] Show/[SubA] Show - 00 [1080p].mkv", 1)
	writeFakeVideo(t, dir, "[SubB] Show/[SubB] Show - 00 [1080p].mkv", 2)

	env := newIdentifyEnv(t, dir)
	env.matcher.results["Show - 00"] = workMatch(101, "某番", "https://s4.anilist.co/s1.jpg", 1)

	env.pass()
	assert.Equal(t, 1, env.matcher.callCount(), "全部目录仅含第 0 集时退回整簇识别，不能静默发 0 次请求")
	view := env.lib.View()
	require.Len(t, view.Clusters, 1)
	require.NotNil(t, view.Clusters[0].Matched)
	assert.Equal(t, 101, view.Clusters[0].Matched.AnilistID)
}

// 升级回归：旧版本在 7 天冷却期内留下的未命中记录（如旧解析器发错关键词的 Nama-Anaru），
// 升级到新 identifyGeneration 后首轮立刻重试并认出；之后同代数内仍遵守 7 天冷却期。
func TestIdentifyRetriesStaleGenerationCooldownImmediately(t *testing.T) {
	dir := t.TempDir()
	writeFakeVideo(t, dir, "[Judas] Nama-Anaru - S01E08.mkv", 8)

	env := newIdentifyEnv(t, dir)
	fid := env.fileID(t, "Nama-Anaru")
	// 模拟旧版（IdentifyGeneration=0）在 1 小时前问过且未命中，仍在 7 天冷却期里
	require.NoError(t, env.store.RecordIdentifyAttempt(fid, "deadbeefdeadbeefdeadbeefdeadbeef", env.now.Add(-time.Hour).UnixMilli()))
	assert.Zero(t, env.store.Snapshot().IdentifyGeneration)

	env.matcher.results["Nama-Anaru"] = workMatch(189999, "学生会也有洞！", "https://s4.anilist.co/na.jpg", 8)

	env.pass()
	require.Equal(t, 1, env.matcher.callCount(), "升级算法代数后应立刻重试旧冷却期里的未命中文件")
	assert.Equal(t, "Nama-Anaru", env.matcher.calls[0].Keyword)
	b, ok := env.store.Binding(fid)
	require.True(t, ok)
	assert.Equal(t, 189999, b.AnilistID)
	assert.Equal(t, identifyGeneration, env.store.Snapshot().IdentifyGeneration)

	// 同一代数下再次出现未命中仍遵守 7 天冷却期，不会每轮重问
	writeFakeVideo(t, dir, "[Sub] Truly Unknown - 01.mkv", 9)
	env.lib.Rescan()
	env.pass()
	callsAfterFirstMiss := env.matcher.callCount()
	env.pass()
	assert.Equal(t, callsAfterFirstMiss, env.matcher.callCount(), "同代数下未命中记录仍受 7 天冷却期保护")
}
