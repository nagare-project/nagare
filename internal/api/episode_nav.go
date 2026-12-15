// 同一个 mpv 窗口里的上一集 / 下一集（装配层）：播放层只认 player.Navigator，邻居从哪来在这里定。
//
// 本地文件：
//   - 若当前文件已明确归属某部作品（所在分组有手动作品关联，或无手动覆盖且文件自身匹配到了 anilistId），
//     在所有同样明确归属该作品的本地正片里按 episodenav.PickInWork 挑，打通同一部番不同字幕组/命名格式的跨簇切集；
//   - 否则在媒体库同一个作品分组（clusterKey，跨库目录合并）里的正片按 episodenav.Pick 挑。
// 磁力：在 api/sources（sources.TorrentNavigator 套在这个导航外面，先认磁力来源，其余交给这里）。
// 在线候选：没有。

package api

import (
	"context"
	"fmt"
	"os"

	"github.com/nagare-project/nagare/internal/episodenav"
	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/player"
	"github.com/nagare-project/nagare/internal/store"
)

// EpisodeNeighbor 返回 fileID 所在作品里 dir 方向（-1 上一集、1 下一集）的邻居集及其配对的
// 外挂对白字幕（没有为空串）。不在媒体库里、不是认出集号的正片、没有邻居时 ok 为 false。
func (s *LibraryService) EpisodeNeighbor(fileID string, dir int) (library.Item, string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cur, cands, confirmed, ok := s.navCandidatesLocked(fileID)
	if !ok {
		return library.Item{}, "", false
	}
	i, ok := pickNavCandidate(cur, cands, dir, confirmed)
	if !ok {
		return library.Item{}, "", false
	}
	return cands[i], s.subs[cands[i].FileID].AbsPath, true
}

// EpisodeNeighbors 返回 fileID 前后的邻居集（没有的一侧为 nil）。每一集开播时调，只读内存。
func (s *LibraryService) EpisodeNeighbors(fileID string) (prev, next *library.Item) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cur, cands, confirmed, ok := s.navCandidatesLocked(fileID)
	if !ok {
		return nil, nil
	}
	pick := func(dir int) *library.Item {
		if i, ok := pickNavCandidate(cur, cands, dir, confirmed); ok {
			it := cands[i]
			return &it
		}
		return nil
	}
	return pick(-1), pick(1)
}

func pickNavCandidate(cur library.Item, cands []library.Item, dir int, confirmed map[string]bool) (int, bool) {
	if confirmed != nil {
		return episodenav.PickInWork(cur, cands, dir, func(it library.Item) bool {
			return confirmed[it.FileID]
		})
	}
	return episodenav.Pick(cur, cands, dir)
}

// clusterWorkID 返回拆分簇 c 的作品 anilistId（无归属为 0）：
//   - 有手动关联记录时以手动关联为准（AssociationManual 返回其 AnilistID，AssociationNone 返回 0）；
//   - 否则取簇内自动匹配的多数票作品。
func clusterWorkID(c library.Cluster, bindings map[string]store.Binding, assocs map[string]store.Association) int {
	if a, ok := assocs[c.ClusterKey]; ok {
		if a.Mode == store.AssociationManual && a.AnilistID > 0 {
			return a.AnilistID
		}
		return 0
	}
	if m := matchedWork(c.Items, bindings); m != nil && m.AnilistID > 0 {
		return m.AnilistID
	}
	return 0
}

// itemWorkStatus 返回文件 fileID 在拆分簇 c 下归属的作品 anilistId，以及该归属是否已被显式确认
// （所在簇为手动关联，或文件自身已有 binding）。未绑定的同簇文件继承簇级自动匹配作品，但 confirmed=false。
func itemWorkStatus(c library.Cluster, fileID string, bindings map[string]store.Binding, assocs map[string]store.Association) (workID int, confirmed bool) {
	if a, ok := assocs[c.ClusterKey]; ok {
		if a.Mode == store.AssociationManual && a.AnilistID > 0 {
			return a.AnilistID, true
		}
		return 0, false
	}
	if b, ok := bindings[fileID]; ok && b.AnilistID > 0 {
		return b.AnilistID, true
	}
	return clusterWorkID(c, bindings, assocs), false
}

// navCandidatesLocked 取 fileID 的条目与候选集：
//   - 若当前文件归属某部作品（workID > 0），收集全库同样归属该 workID 的全部文件，并记录哪些文件
//     已显式确认归属该作品（confirmed 非 nil）：双方均显式确认时可跨字幕组/不同命名切集，
//     未绑定的同簇文件仍保留 sameWork 校验以防混放目录串番；
//   - 否则退回它所在作品分组的全部文件（同一个 clusterKey 出现在多个库目录里时合并；若已按作品拆分，
//     只取 fileID 所在子簇内的目录，confirmed=nil）。
//
// 调用方持 s.mu 读锁。
//
// 同一个 fileId 在两个库目录里各有一份副本时两份都留着（路径不同）：Pick 按 FileID 跳过当前这一集
// 的所有副本，邻居的副本之间按「与当前同目录」挑 —— 合并成一份反而会丢掉这个信息。
// 只去掉完全相同的条目（同一个文件在同一次扫描里出现两次）。
func (s *LibraryService) navCandidatesLocked(fileID string) (library.Item, []library.Item, map[string]bool, bool) {
	cur, ok := s.items[fileID]
	if !ok {
		return library.Item{}, nil, nil, false
	}
	key, ok := s.fileCluster[fileID]
	if !ok {
		return library.Item{}, nil, nil, false
	}
	snap := s.st.Snapshot()
	type copyKey struct{ id, abs string }
	seen := map[copyKey]bool{}

	resolved, found := s.resolveFileClusterLocked(fileID, snap)
	if found {
		if workID, _ := itemWorkStatus(resolved, fileID, snap.Bindings, snap.Associations); workID > 0 {
			var cands []library.Item
			confirmed := map[string]bool{}
			for _, ce := range resolveClusters(s.clusters, snap.Bindings, snap.Associations) {
				c := ce.cluster
				for _, g := range c.Groups {
					for _, it := range g.Items {
						w, isConfirmed := itemWorkStatus(c, it.FileID, snap.Bindings, snap.Associations)
						if w != workID {
							continue
						}
						if isConfirmed {
							confirmed[it.FileID] = true
						}
						k := copyKey{it.FileID, it.AbsPath}
						if !seen[k] {
							seen[k] = true
							cands = append(cands, it)
						}
					}
				}
			}
			return cur, cands, confirmed, true
		}
	}

	var allowedGroups map[string]bool
	if found {
		allowedGroups = make(map[string]bool, len(resolved.Groups))
		for _, g := range resolved.Groups {
			allowedGroups[g.GroupKey] = true
		}
	}
	var cands []library.Item
	for _, ce := range s.clusters {
		if ce.cluster.ClusterKey != key {
			continue
		}
		for _, g := range ce.cluster.Groups {
			if allowedGroups != nil && !allowedGroups[g.GroupKey] {
				continue
			}
			for _, it := range g.Items {
				k := copyKey{it.FileID, it.AbsPath}
				if !seen[k] {
					seen[k] = true
					cands = append(cands, it)
				}
			}
		}
	}
	return cur, cands, nil, true
}

// EpisodeNavigator 是 player.Navigator 的装配实现（本地媒体库这一半）。
type EpisodeNavigator struct {
	lib *LibraryService
}

// NewEpisodeNavigator 用媒体库找本地文件的邻居集。
func NewEpisodeNavigator(lib *LibraryService) *EpisodeNavigator {
	return &EpisodeNavigator{lib: lib}
}

// Neighbors 报告 src 前后有没有可切的集。
func (n *EpisodeNavigator) Neighbors(src player.MediaSource) player.Neighbors {
	item, ok := player.LocalItem(src)
	if !ok {
		return player.Neighbors{}
	}
	prev, next := n.lib.EpisodeNeighbors(item.FileID)
	return player.Neighbors{Prev: navNeighbor(prev), Next: navNeighbor(next)}
}

// Open 把 dir 方向的邻居准备成可播放的源：重新在媒体库里找一次（播放期间可能重扫过），
// 再确认文件还在原位置。网络盘上 os.Stat 可能卡住，所以 ctx 取消时不等它。
func (n *EpisodeNavigator) Open(ctx context.Context, src player.MediaSource, dir player.Direction) (player.Opened, error) {
	item, ok := player.LocalItem(src)
	if !ok {
		return player.Opened{}, errs.New(errs.CategoryInput, "player.nav",
			"这个来源不能切"+dirLabel(dir), "回到网页上选这一集播放")
	}
	target, subPath, ok := n.lib.EpisodeNeighbor(item.FileID, int(dir))
	if !ok {
		return player.Opened{}, errs.New(errs.CategoryFS, "player.nav",
			"没有"+dirLabel(dir)+"了", "媒体库里已经找不到它（可能刚重新扫描过）")
	}
	if err := statWithin(ctx, target.AbsPath); err != nil {
		if ctx.Err() != nil {
			return player.Opened{}, errs.Wrap(errs.CategoryPlayback, "player.nav", "切集已取消", "", err)
		}
		return player.Opened{}, errs.Wrap(errs.CategoryFS, "player.nav",
			dirLabel(dir)+"的文件不见了："+target.FileName, "重新扫描媒体库后再试", err)
	}
	return player.Opened{Source: player.NewLocalSource(target), SubPath: subPath}, nil
}

// statWithin 确认文件存在；ctx 先结束就不等了（卡住的 stat 留在后台自己结束）。
func statWithin(ctx context.Context, path string) error {
	done := make(chan error, 1)
	go func() {
		_, err := os.Stat(path)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// navNeighbor 把库条目翻成界面上的邻居（「第 5 集」）。
func navNeighbor(it *library.Item) *player.Neighbor {
	if it == nil || it.Episode == nil {
		return nil
	}
	return NeighborForEpisode(*it.Episode)
}

// NeighborForEpisode 是界面上的邻居（「第 5 集」）。本地文件与 api/sources 的磁力共用这一份写法。
func NeighborForEpisode(ep int) *player.Neighbor {
	return &player.Neighbor{Episode: ep, Label: fmt.Sprintf("第 %d 集", ep)}
}

func dirLabel(dir player.Direction) string {
	if dir == player.DirectionPrev {
		return "上一集"
	}
	return "下一集"
}
