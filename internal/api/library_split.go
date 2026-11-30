package api

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
)

// 多目录同标题簇拆分 —— 移植自 animego splitClusterByFolder.js（#242）。
//
// Clusterize 只按归一化标题归簇，同一部番第一季的文件夹和续作落在根目录的「Show - 16」
// 标题相同，会被合进同一个簇。只要目录之间通过正片识别出明确不同的作品（或已有拆出的
// 手动关联），就在这里按目录拆成各自独立的簇：
//   - 根目录下的散文件（__root__ / __root__/*）合算作同一个逻辑目录
//   - 只有明确分歧才拆：还没认出来或没索引的目录留在原簇，不会凭空拆出未绑定卡片
//   - 纯特典 / OVA 目录以及仅含第 0 集的目录不发言也不拆离所属番剧
//   - 拆之前先在整簇范围内按 fileId 去重副本，防止同一文件被拆到两个簇里
//   - 已有手动关联（包括外接盘临时移除而保留在 store 里的 baseKey / baseKey~N）不会被抢占或覆盖

type logicalFolder struct {
	key    string
	groups []library.Group
}

func (f logicalFolder) items() []library.Item {
	var out []library.Item
	for _, g := range f.groups {
		out = append(out, g.Items...)
	}
	return out
}

// groupByLogicalFolder 把簇内的 Group 按逻辑目录归拢，保持目录首次出现的顺序。
func groupByLogicalFolder(groups []library.Group) []logicalFolder {
	var out []logicalFolder
	at := map[string]int{}
	for _, g := range groups {
		fk := library.FolderOf(g)
		i, ok := at[fk]
		if !ok {
			at[fk] = len(out)
			out = append(out, logicalFolder{key: fk, groups: []library.Group{g}})
			continue
		}
		out[i].groups = append(out[i].groups, g)
	}
	return out
}

// canSpeak：只有带正集号（>0）的正片才能代表一个目录发言（与 identifyCandidates(mainOnly=true)
// 口径一致）。特典、剧场版以及第 0 集（先行/总集篇）常有独立条目，不用于拆分目录。
func canSpeak(rep *library.Item) bool {
	return rep != nil && rep.Episode != nil && *rep.Episode > 0 && rep.ParsedKind == "main"
}

// partKey 决定目录归入哪个子簇。零值表示「暂无明确身份」（不触发拆分，留在锚点簇）。
type partKey struct {
	assocKey   string // 非空：按关联键独立成组（baseKey 的 none 关联，或任意 baseKey~N 关联）
	anilistID  int    // >0：按作品 ID 归组（正片自动匹配，或 baseKey 的 manual 关联）
	unassigned bool   // true：新加入且未识别、且明确不在完整 baseKey 关联成员内的目录
}

func (k partKey) isZero() bool { return k.assocKey == "" && k.anilistID == 0 && !k.unassigned }

// resolveClusters 先按 clusterKey 跨库目录合并并去重副本，再对簇按目录作品分歧拆分。
func resolveClusters(raw []clusterEntry, bindings map[string]store.Binding, assocs map[string]store.Association) []clusterEntry {
	merged := mergeByKey(raw)
	out := make([]clusterEntry, 0, len(merged))
	for _, ce := range merged {
		ce = dedupeClusterCopies(ce)
		out = append(out, splitClusterByFolder(ce, bindings, assocs)...)
	}
	return out
}

// resolveFamily 只对某一个 baseKey 对应的原始簇做合并与拆分，供按 fileID / clusterKey 查询的高频路径使用，
// 避免每次查询重算全库。
func resolveFamily(raw []clusterEntry, baseKey string, bindings map[string]store.Binding, assocs map[string]store.Association) []clusterEntry {
	var family []clusterEntry
	for _, ce := range raw {
		if ce.cluster.ClusterKey == baseKey {
			family = append(family, ce)
		}
	}
	if len(family) == 0 {
		return nil
	}
	return resolveClusters(family, bindings, assocs)
}

// dedupeClusterCopies 在拆分前去掉单簇内跨目录重复的同一 fileId 副本，避免同一文件落到两个子簇里。
func dedupeClusterCopies(ce clusterEntry) clusterEntry {
	if len(ce.cluster.Groups) < 2 {
		return ce
	}
	seen := map[string]bool{}
	changed := false
	groups := make([]library.Group, 0, len(ce.cluster.Groups))
	for _, g := range ce.cluster.Groups {
		kept := make([]library.Item, 0, len(g.Items))
		for _, it := range g.Items {
			if seen[it.FileID] {
				changed = true
				continue
			}
			seen[it.FileID] = true
			kept = append(kept, it)
		}
		if len(kept) == 0 {
			changed = true
			continue
		}
		if len(kept) != len(g.Items) {
			g.Items = kept
		}
		groups = append(groups, g)
	}
	if !changed {
		return ce
	}
	ce.cluster = library.ClusterOfGroups(ce.cluster, groups, "")
	return ce
}

// reservedSplitKeys 预占 baseKey 及其在 store 中已存在的所有 baseKey~* 键（含外接盘拔出后暂未出现的键），
// 防止新拆出的子簇抢占并覆写已有手动关联。
func reservedSplitKeys(baseKey string, assocs map[string]store.Association) map[string]bool {
	used := map[string]bool{baseKey: true}
	prefix := baseKey + "~"
	for k := range assocs {
		if strings.HasPrefix(k, prefix) {
			used[k] = true
		}
	}
	return used
}

// allocSplitKey 在 used 集合外分配最小的 URL 安全拆分键 baseKey~N。
func allocSplitKey(baseKey string, used map[string]bool) string {
	for n := 1; ; n++ {
		candidate := fmt.Sprintf("%s~%d", baseKey, n)
		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
}

// splitClusterByFolder 把目录间识别到不同作品的多目录簇拆开；拥有原 baseKey 关联的分桶（或锚点目录）
// 保留原 baseKey，其余分桶复用既有 baseKey~N 或分配未被占用的 baseKey~N。
func splitClusterByFolder(ce clusterEntry, bindings map[string]store.Binding, assocs map[string]store.Association) []clusterEntry {
	baseKey := ce.cluster.ClusterKey
	usedKeys := reservedSplitKeys(baseKey, assocs)
	folders := groupByLogicalFolder(ce.cluster.Groups)
	if len(folders) < 2 {
		// 单目录情形：如果原先的 baseKey 对应目录已被移除，剩下的目录其实归属某个拆出的 baseKey~N 关联，
		// 保留 baseKey~N 键，避免 reconcileAssociations 把已移除目录的 baseKey 关联错覆盖上来。
		if key, _, ok := matchingFolderAssoc(ce.cluster.Items, baseKey, assocs); ok && key != baseKey {
			ce.cluster.ClusterKey = key
			return []clusterEntry{ce}
		}
		// 若 baseKey 上存着属于另一目录的关联（与当前目录零重合），且当前目录正片已明确识别到
		// 不同的作品（或 baseKey 关联为 none），分配独立键避免张冠李戴覆盖已移除目录的关联。
		if a, hasBase := assocs[baseKey]; hasBase && len(a.Members) > 0 && assocOverlap(ce.cluster.Items, a) == 0 {
			if m := tallyMatches(ce.cluster.Items, bindings, true); m != nil && m.AnilistID > 0 {
				if a.Mode != store.AssociationManual || m.AnilistID != a.AnilistID {
					ce.cluster.ClusterKey = allocSplitKey(baseKey, usedKeys)
					return []clusterEntry{ce}
				}
			}
		}
		return []clusterEntry{ce}
	}

	rep := ce.cluster.Representative
	if !canSpeak(rep) {
		return []clusterEntry{ce}
	}
	anchorIdx := -1
	for i, f := range folders {
		if folderHasItem(f, rep.FileID) {
			anchorIdx = i
			break
		}
	}
	if anchorIdx < 0 {
		return []clusterEntry{ce}
	}

	// 判断 baseKey 关联是否拥有完整成员列表（未被 MaxAssociationMembers 截断）且已覆盖本簇中的某个目录。
	// 若成立，则与该关联零重合且尚未识别的新目录不应被吞并进 baseKey（否则 Rescan 会把新目录写进
	// baseKey.Members，进而永久阻断后台识别）。
	baseAssoc, hasBase := assocs[baseKey]
	baseExact := hasBase && len(baseAssoc.Members) > 0 && baseAssoc.MemberCount <= len(baseAssoc.Members)
	baseCovered := false
	if baseExact {
		for _, f := range folders {
			if assocOverlap(f.items(), baseAssoc) > 0 {
				baseCovered = true
				break
			}
		}
	}

	ids := make([]partKey, len(folders))
	for i, f := range folders {
		items := f.items()
		if i != anchorIdx && !canSpeak(library.PickRepresentative(items)) {
			continue
		}
		id := folderPartKey(items, baseKey, bindings, assocs)
		if id.isZero() && baseExact && baseCovered && assocOverlap(items, baseAssoc) == 0 {
			id = partKey{unassigned: true}
		}
		ids[i] = id
	}

	anchorID := ids[anchorIdx]
	if anchorID.isZero() {
		// 锚点未知时，只允许拆分出已有 baseKey~N 手动关联的目录；其余目录不动，
		// 避免锚点还没识别出来就把整簇拆散。
		anySplitAssoc := false
		for i := range folders {
			if i == anchorIdx {
				continue
			}
			if ids[i].assocKey != "" && ids[i].assocKey != baseKey {
				anySplitAssoc = true
			} else {
				ids[i] = partKey{}
			}
		}
		if !anySplitAssoc {
			return []clusterEntry{ce}
		}
	}

	type partBucket struct {
		key    partKey
		groups []library.Group
	}
	// 锚点恒为 0 号分桶，其余按目录出现顺序建桶。
	buckets := []partBucket{{key: anchorID}}
	bucketAt := map[partKey]int{anchorID: 0}
	for i, f := range folders {
		pk := ids[i]
		if pk.isZero() {
			pk = anchorID
		}
		idx, ok := bucketAt[pk]
		if !ok {
			idx = len(buckets)
			bucketAt[pk] = idx
			buckets = append(buckets, partBucket{key: pk})
		}
		buckets[idx].groups = append(buckets[idx].groups, f.groups...)
	}
	if len(buckets) == 1 {
		return []clusterEntry{ce}
	}

	// 记录原分组顺序，每个子簇内保持原顺序。
	groupOrder := make(map[string]int, len(ce.cluster.Groups))
	for i, g := range ce.cluster.Groups {
		groupOrder[g.GroupKey] = i
	}

	// 如果原 baseKey 上已有手动关联且覆盖某个分桶（如原先只有第一季目录并手动关联，
	// 后来新目录进来抢走锚点位置），让拥有该关联的分桶继续保留 baseKey。
	baseOwner := 0
	if hasBase {
		bestOverlap := 0
		for i, b := range buckets {
			var bItems []library.Item
			for _, g := range b.groups {
				bItems = append(bItems, g.Items...)
			}
			if key, _, ok := matchingFolderAssoc(bItems, baseKey, assocs); ok && key == baseKey {
				ov := assocOverlap(bItems, baseAssoc)
				if ov > bestOverlap {
					bestOverlap = ov
					baseOwner = i
				}
			}
		}
	}

	out := make([]clusterEntry, 0, len(buckets))
	for i, b := range buckets {
		groups := slices.Clone(b.groups)
		slices.SortStableFunc(groups, func(a, b library.Group) int {
			return groupOrder[a.GroupKey] - groupOrder[b.GroupKey]
		})
		key := baseKey
		if i != baseOwner {
			if k := b.key.assocKey; k != "" && k != baseKey {
				key = k
			} else {
				key = allocSplitKey(baseKey, usedKeys)
			}
		}
		part := library.ClusterOfGroups(ce.cluster, groups, key)
		conf := library.MatchCluster(part, nil).Confidence
		out = append(out, clusterEntry{cluster: part, confidence: conf})
	}
	return out
}

func folderHasItem(f logicalFolder, fileID string) bool {
	for _, g := range f.groups {
		for _, it := range g.Items {
			if it.FileID == fileID {
				return true
			}
		}
	}
	return false
}

// folderPartKey 读取一个目录的作品身份：
//  1. 优先命中归属本簇（baseKey 或 baseKey~N）且成员覆盖该目录的手动关联；
//  2. 否则读该目录正片在 bindings 中的最高票作品 ID。
func folderPartKey(items []library.Item, baseKey string, bindings map[string]store.Binding, assocs map[string]store.Association) partKey {
	if key, a, ok := matchingFolderAssoc(items, baseKey, assocs); ok {
		if key != baseKey || a.Mode != store.AssociationManual || a.AnilistID <= 0 {
			return partKey{assocKey: key}
		}
		return partKey{anilistID: a.AnilistID}
	}
	if m := tallyMatches(items, bindings, true); m != nil && m.AnilistID > 0 {
		return partKey{anilistID: m.AnilistID}
	}
	return partKey{}
}

// matchingFolderAssoc 在属于 baseKey 家族（baseKey 或 baseKey~*）的关联里，
// 找出与目录文件重合最多的一条；同票按键字典序取前，结果确定。
func matchingFolderAssoc(items []library.Item, baseKey string, assocs map[string]store.Association) (string, store.Association, bool) {
	if len(assocs) == 0 || len(items) == 0 {
		return "", store.Association{}, false
	}
	itemSet := make(map[string]bool, len(items))
	for _, it := range items {
		itemSet[it.FileID] = true
	}
	prefix := baseKey + "~"
	bestKey := ""
	bestOverlap := 0
	for k, a := range assocs {
		if k != baseKey && !strings.HasPrefix(k, prefix) {
			continue
		}
		overlap := 0
		for _, id := range a.Members {
			if itemSet[id] {
				overlap++
			}
		}
		if overlap == 0 {
			continue
		}
		if overlap > bestOverlap || (overlap == bestOverlap && (bestKey == "" || k < bestKey)) {
			bestKey = k
			bestOverlap = overlap
		}
	}
	if bestKey == "" {
		return "", store.Association{}, false
	}
	return bestKey, assocs[bestKey], true
}

func assocOverlap(items []library.Item, a store.Association) int {
	if len(items) == 0 || len(a.Members) == 0 {
		return 0
	}
	itemSet := make(map[string]bool, len(items))
	for _, it := range items {
		itemSet[it.FileID] = true
	}
	n := 0
	for _, id := range a.Members {
		if itemSet[id] {
			n++
		}
	}
	return n
}
