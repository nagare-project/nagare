package api

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/animego"
	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/store"
)

// 本地作品分组 ↔ 目录作品的手动关联（PUT /api/library/association）。
//
// 自动匹配（文件名 + 16MB hash 交给 animego）会认错，而认错的后果是每次看完都把进度
// 写到别的作品上。关联让用户说了算：按作品分组（clusterKey）认，存进 store；
// 播放时以它为准（下一步接入 player）。只用到 animego 的元数据读一条线（红线 2）。

const (
	// maxClusterKeyBytes 是请求里 clusterKey 的长度上限。正常的键是 8 位 hex；
	// 认不出标题的分组退化为目录相对路径，也不会超过路径长度上限。
	maxClusterKeyBytes = 4096
	// maxAssocTitleRunes / maxAssocCoverBytes 限制落盘的上游字段：每次写进度都会整份重写
	// state.json，上游给一个异常大的值不该让之后的每次写入都背着它。
	maxAssocTitleRunes = 200
	maxAssocCoverBytes = 2048
	// assocCoverPrefix 是封面端点下关联封面的子路径：/art/<能力段>/assoc/<clusterKey>。
	assocCoverPrefix = "assoc/"
)

// associationCatalogTimeout 是手动关联在缓存与本地 Binding 均未命中时，请求公网目录的短超时
// （严格短于前端 4s 兜底超时，避免前后端并发竞态）。变量仅用于单测缩短等待。
var associationCatalogTimeout = 2500 * time.Millisecond

// ViewAssociation 是作品分组的手动关联投影；nil 表示没认过，走自动匹配。
type ViewAssociation struct {
	Mode      string `json:"mode"` // manual | none
	AnilistID int    `json:"anilistId,omitempty"`
	Title     string `json:"title,omitempty"`
	SetAt     int64  `json:"setAt"`
	// SyncedElsewhere 是已经看完并回写到了【别的】作品的集。nagare 不撤销
	// （用户 2026-10-07 定），界面据此给出去那部作品改进度的入口。
	SyncedElsewhere []store.SyncedRecord `json:"syncedElsewhere,omitempty"`
}

func toViewAssociation(a store.Association) *ViewAssociation {
	return &ViewAssociation{Mode: a.Mode, AnilistID: a.AnilistID, Title: a.Title, SetAt: a.SetAt, SyncedElsewhere: a.SyncedElsewhere}
}

// assocCoverURL 拼出关联作品的封面地址；没有前缀或没有封面时返回空串。
// 与 artURL 同理：给客户端的是 clusterKey，真实图床地址留在服务端。
// 封面响应按 immutable 缓存，而同一个 clusterKey 可以改认成别的作品 —— 地址带上作品 ID 与
// 设定时间，改了关联就是新地址（处理器只看路径，不看查询参数）。
func assocCoverURL(prefix, clusterKey string, a store.Association) string {
	if prefix == "" || a.Mode != store.AssociationManual || a.CoverURL == "" {
		return ""
	}
	return prefix + "/" + assocCoverPrefix + url.PathEscape(clusterKey) +
		"?v=" + strconv.Itoa(a.AnilistID) + "-" + strconv.FormatInt(a.SetAt, 10)
}

// associatedCover 是认定过作品之后该显示的封面：认定的那部作品的封面优先，
// 它没有封面时才用自动匹配来的（ApplyAssociation 已经把指向别处的匹配作废了）；
// 标为「不是目录里的作品」就不显示任何作品封面。
func associatedCover(prefix, clusterKey string, a store.Association, matched string) string {
	if a.Mode != store.AssociationManual {
		return ""
	}
	if cover := assocCoverURL(prefix, clusterKey, a); cover != "" {
		return cover
	}
	return matched
}

type associationResult struct {
	Association *ViewAssociation `json:"association"`
}

// ViewMatch 是自动匹配到的作品。
type ViewMatch struct {
	AnilistID int    `json:"anilistId"`
	Title     string `json:"title,omitempty"`
}

// matchedWork 取簇内匹配到最多集的那部作品；票数相同时取 ID 小的（结果可复现）。
// 只让正片投票：OVA、特典自动匹配时常常落到它们自己的条目上，与正片平票时
// 会把 OVA 那部推荐成「自动匹配」，一键确认就把整组记错了。没有正片匹配过才看全部。
func matchedWork(items []library.Item, bindings map[string]store.Binding) *ViewMatch {
	if m := tallyMatches(items, bindings, true); m != nil {
		return m
	}
	return tallyMatches(items, bindings, false)
}

func tallyMatches(items []library.Item, bindings map[string]store.Binding, mainOnly bool) *ViewMatch {
	votes := map[int]int{}
	titles := map[int]string{}
	for _, it := range items {
		b := bindings[it.FileID]
		if b.AnilistID <= 0 || (mainOnly && it.ParsedKind != "main") {
			continue
		}
		votes[b.AnilistID]++
		if titles[b.AnilistID] == "" {
			titles[b.AnilistID] = b.Title
		}
	}
	best := 0
	for id, n := range votes {
		if best == 0 || n > votes[best] || (n == votes[best] && id < best) {
			best = id
		}
	}
	if best == 0 {
		return nil
	}
	return &ViewMatch{AnilistID: best, Title: titles[best]}
}

// ClusterFiles 返回作品分组当前的全部 fileId（去重）；包含按目录拆分后的子簇键（baseKey~N）。
// 第二个返回值为 false 表示这次扫描里没有这个分组。
func (s *LibraryService) ClusterFiles(clusterKey string) ([]string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	// 只对可能产出 clusterKey 的原始簇家族做局部拆分，避免全库重算。
	var candidates []clusterEntry
	for _, ce := range s.clusters {
		base := ce.cluster.ClusterKey
		if base == clusterKey || strings.HasPrefix(clusterKey, base+"~") {
			candidates = append(candidates, ce)
		}
	}
	if len(candidates) == 0 {
		return nil, false
	}
	snap := s.st.Snapshot()
	var ids []string
	seen := map[string]bool{}
	found := false
	for _, ce := range resolveClusters(candidates, snap.Bindings, snap.Associations) {
		if ce.cluster.ClusterKey != clusterKey {
			continue
		}
		found = true
		ids = appendNew(ids, ce.cluster.Items, seen)
	}
	return ids, found
}

// resolveFileClusterLocked 返回文件当前所属的拆分后 clusterKey 与条目列表（只对所在原始簇家族局部计算）。
// 调用方必须已持有 s.mu 读锁。
func (s *LibraryService) resolveFileClusterLocked(fileID string, snap store.Data) (library.Cluster, bool) {
	rawKey, ok := s.fileCluster[fileID]
	if !ok {
		return library.Cluster{}, false
	}
	for _, ce := range resolveFamily(s.clusters, rawKey, snap.Bindings, snap.Associations) {
		for _, it := range ce.cluster.Items {
			if it.FileID == fileID {
				return ce.cluster, true
			}
		}
	}
	return library.Cluster{}, false
}

// fileAssociationState 原子返回文件当前最新的拆分 clusterKey 以及它是否已有手动关联（供后台识别写回前核对）。
func (s *LibraryService) fileAssociationState(fileID string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := s.st.Snapshot()
	c, ok := s.resolveFileClusterLocked(fileID, snap)
	if !ok {
		return "", false
	}
	_, associated := snap.Associations[c.ClusterKey]
	return c.ClusterKey, associated
}

// AssociationFor 返回某个文件所在作品分组的手动关联（播放器经 player.Options.Association 调用）。
// 按拆分后的 clusterKey 查而不是按关联记下的成员查：成员最多只记 64 个，长篇后面的集查不到。
//
// 查 store 时仍持读锁：重扫在同一把锁的写锁里迁移关联、换索引，读到的键与关联一定是同一次扫描的
// （锁序 s.mu → store.mu，与 Rescan 一致）。
func (s *LibraryService) AssociationFor(fileID string) (store.Association, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := s.st.Snapshot()
	c, ok := s.resolveFileClusterLocked(fileID, snap)
	if !ok {
		return store.Association{}, false
	}
	a, ok := snap.Associations[c.ClusterKey]
	return a, ok
}

// GroupEpisodes 返回文件所在作品分组里全部正片的集号（去重、升序），播放器据此判断
// 这组文件是不是跨季连续编号（见 internal/player/episodes.go）。不在媒体库里的文件返回 nil。
func (s *LibraryService) GroupEpisodes(fileID string) []int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := s.st.Snapshot()
	c, ok := s.resolveFileClusterLocked(fileID, snap)
	if !ok {
		return nil
	}
	seen := map[int]bool{}
	var out []int
	for _, it := range c.Items {
		if it.ParsedKind == "main" && it.Episode != nil && *it.Episode > 0 && !seen[*it.Episode] {
			seen[*it.Episode] = true
			out = append(out, *it.Episode)
		}
	}
	slices.Sort(out)
	return out
}

// withRescanLock 让 fn 与重扫串行。
func (s *LibraryService) withRescanLock(fn func()) {
	s.rescanMu.Lock()
	defer s.rescanMu.Unlock()
	fn()
}

// appendNew 追加还没见过的 fileId。fileId 是「文件名|大小|修改时间」，与路径无关 ——
// 两个库目录里一模一样的副本是同一个 id。
func appendNew(ids []string, items []library.Item, seen map[string]bool) []string {
	for _, it := range items {
		if !seen[it.FileID] {
			seen[it.FileID] = true
			ids = append(ids, it.FileID)
		}
	}
	return ids
}

// syncAssociations 让已存的关联跟上这次扫描（见 reconcileAssociations）。
// 失败只记日志：关联没跟上的代价是这一轮显示成「没认过」，不该拖垮整次扫描。
func (s *LibraryService) syncAssociations(clusters []clusterEntry) {
	current := map[string][]string{}
	seen := map[string]map[string]bool{}
	for _, ce := range clusters {
		key := ce.cluster.ClusterKey
		if seen[key] == nil {
			seen[key] = map[string]bool{}
		}
		current[key] = appendNew(current[key], ce.cluster.Items, seen[key])
	}
	err := s.st.UpdateAssociations(func(all map[string]store.Association) bool {
		return reconcileAssociations(all, current)
	})
	if err != nil {
		log.Printf("library: 更新作品关联失败：%v", err)
	}
}

// reconcileAssociations 让关联跟上这次扫描出的作品分组（current：clusterKey → 全部 fileId，已去重）：
//   - 键还在：成员刷新成分组当前的文件；
//   - 键不见了（解析语料更新、目录改名都会让 clusterKey 变）：在还没有关联的分组里找一个
//     与旧成员【两边都过半】重合的分组，把关联迁过去。只看旧成员这一边不够 ——
//     第一季、第二季被合进同一个分组时，第一季的关联会盖住第二季的集。
//     多个配对同时成立时，重合多的先配；
//   - 都找不到就原样留着 —— 多半是外接盘没插、这个目录这次扫描失败，插上就对上了。
//
// 就地修改 all，返回是否有改动。
func reconcileAssociations(all map[string]store.Association, current map[string][]string) bool {
	changed := false
	taken := map[string]bool{}
	var orphans []string
	for key, a := range all {
		files, ok := current[key]
		if !ok {
			orphans = append(orphans, key)
			continue
		}
		taken[key] = true
		if members := capMembers(files); !slices.Equal(members, a.Members) || a.MemberCount != len(files) {
			a.Members, a.MemberCount = members, len(files)
			all[key] = a
			changed = true
		}
	}

	moved := map[string]bool{}
	for _, m := range migrationCandidates(all, orphans, current, taken) {
		if moved[m.orphan] || taken[m.target] {
			continue
		}
		a := all[m.orphan]
		a.Members, a.MemberCount = capMembers(current[m.target]), len(current[m.target])
		all[m.target] = a
		delete(all, m.orphan)
		moved[m.orphan], taken[m.target] = true, true
		changed = true
	}
	return changed
}

type migration struct {
	orphan, target string
	overlap        int
}

// migrationCandidates 列出所有「两边都过半」的（旧键 → 新分组）配对，重合多的在前，
// 重合一样时按键排序（结果可复现）。
//
// 旧成员只记了前 64 个，新分组那一边分两步判断：抽样的 64 个里过半，且新分组的集数
// 不超过旧分组总集数的两倍 —— 否则上百集的长篇遇上两季合簇，抽样看着全对，实际一半是别的季。
func migrationCandidates(all map[string]store.Association, orphans []string, current map[string][]string, taken map[string]bool) []migration {
	var out []migration
	for _, old := range orphans {
		a := all[old]
		if len(a.Members) == 0 {
			continue
		}
		members := make(map[string]bool, len(a.Members))
		for _, id := range a.Members {
			members[id] = true
		}
		total := max(a.MemberCount, len(a.Members))
		for key, files := range current {
			if taken[key] || len(files) >= total*2 {
				continue
			}
			n := 0
			for _, id := range files {
				if members[id] {
					n++
				}
			}
			if n*2 > len(members) && n*2 > min(len(files), store.MaxAssociationMembers) {
				out = append(out, migration{orphan: old, target: key, overlap: n})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].overlap != out[j].overlap {
			return out[i].overlap > out[j].overlap
		}
		if out[i].orphan != out[j].orphan {
			return out[i].orphan < out[j].orphan
		}
		return out[i].target < out[j].target
	})
	return out
}

func capMembers(files []string) []string {
	if len(files) > store.MaxAssociationMembers {
		files = files[:store.MaxAssociationMembers]
	}
	return append([]string(nil), files...)
}

// putAssociation 设定 / 清除一个作品分组的关联。
//
//	{"clusterKey": "...", "mode": "manual", "anilistId": 154587}  认定为某部目录作品
//	{"clusterKey": "...", "mode": "none"}                          不是目录里的作品
//	{"clusterKey": "...", "mode": "auto"}                          回到自动匹配
func (h *Handler) putAssociation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClusterKey string `json:"clusterKey"`
		Mode       string `json:"mode"`
		AnilistID  int    `json:"anilistId"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.ClusterKey == "" || len(req.ClusterKey) > maxClusterKeyBytes {
		writeErr(w, errs.New(errs.CategoryInput, "library.association", "缺少作品分组", ""))
		return
	}
	switch req.Mode {
	case store.AssociationManual:
		if req.AnilistID < 1 || req.AnilistID > math.MaxInt32 {
			writeErr(w, errs.New(errs.CategoryInput, "library.association", "无效的作品 ID", ""))
			return
		}
	case store.AssociationNone, "auto":
	default:
		writeErr(w, errs.New(errs.CategoryInput, "library.association", "未知的关联方式", "可选 manual / none / auto"))
		return
	}

	// 先看一眼分组还在不在：不为一个已经消失的分组去请求上游
	files, ok := h.deps.Lib.ClusterFiles(req.ClusterKey)
	if !ok && req.Mode != "auto" {
		writeVanished(w)
		return
	}
	var a *store.Association
	switch req.Mode {
	case store.AssociationManual:
		if !h.requireCatalog(w) {
			return
		}
		var ok bool
		if a, ok = h.manualAssociation(w, r, files, req.AnilistID); !ok {
			return
		}
	case store.AssociationNone:
		a = &store.Association{Mode: store.AssociationNone}
	}
	// 从读分组成员到落盘与重扫串行：中间插进一次重扫，关联就会写在一个刚被换掉的键上。
	// 锁在请求上游之后才拿，网络慢不会卡住重扫。
	h.deps.Lib.withRescanLock(func() { h.commitAssociation(w, r, req.ClusterKey, a) })
}

// commitAssociation 在重扫锁内落盘关联（a 为 nil 表示回到自动匹配）。
func (h *Handler) commitAssociation(w http.ResponseWriter, r *http.Request, clusterKey string, a *store.Association) {
	// 客户端已取消或断开时不继续落盘，避免迟到的关联写盘与后续播放发生竞态。
	if r.Context().Err() != nil {
		return
	}
	files, inLibrary := h.deps.Lib.ClusterFiles(clusterKey)
	_, stored := h.deps.Store.Association(clusterKey)
	switch {
	case !inLibrary && a == nil && stored:
		// 分组不在了（盘没插、目录删了）也要能把它的关联删掉，否则这条记录永远清不掉
		h.applyAssociation(w, clusterKey, nil, nil)
		return
	case !inLibrary:
		writeVanished(w)
		return
	case a == nil && !stored:
		// 从没认过的分组本来就在自动匹配：什么都不动，不为一次重复点击清掉它的匹配缓存
		httpserver.WriteJSON(w, http.StatusOK, associationResult{})
		return
	case h.playingAny(files):
		// 播放中的那一集在结束时会按开播时的匹配回写进度；这时改关联，那次回写会绕过这里的记录
		httpserver.WriteError(w, http.StatusConflict, "正在播放这部作品，停止播放后再改")
		return
	}
	if a != nil {
		a.Members, a.MemberCount = capMembers(files), len(files)
		a.SetAt = h.deps.Lib.now().UnixMilli()
	}
	h.applyAssociation(w, clusterKey, a, files)
}

// dismissSyncedElsewhere 去掉「已回写到别的作品」里某部作品的记录：
//
//	{"clusterKey": "...", "anilistId": 999}
func (h *Handler) dismissSyncedElsewhere(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClusterKey string `json:"clusterKey"`
		AnilistID  int    `json:"anilistId"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.ClusterKey == "" || len(req.ClusterKey) > maxClusterKeyBytes || req.AnilistID < 1 || req.AnilistID > math.MaxInt32 {
		writeErr(w, errs.New(errs.CategoryInput, "library.association", "缺少作品分组或作品 ID", ""))
		return
	}
	a, ok, err := h.deps.Store.DismissSyncedElsewhere(req.ClusterKey, req.AnilistID)
	switch {
	case err != nil:
		writeErr(w, errs.Wrap(errs.CategoryStorage, "library.association", "保存作品关联失败", "", err))
	case !ok:
		// 比如另一个标签页刚把它改回了自动匹配
		httpserver.WriteError(w, http.StatusConflict, "这个分组已经没有作品关联了，刷新页面后再试")
	default:
		httpserver.WriteJSON(w, http.StatusOK, associationResult{Association: toViewAssociation(a)})
	}
}

func writeVanished(w http.ResponseWriter) {
	httpserver.WriteError(w, http.StatusConflict, "媒体库里已经没有这个作品分组了（可能刚重新扫描过），刷新页面后再试")
}

// manualAssociation 决定关联记录的标题与封面。不收客户端给的值：封面地址要经 /art 转发，
// 收了就等于让页面指定 nagare 去请求什么地址。失败时已写好响应。
//
// 优先级：1. 目录内存/磁盘缓存（命中过期时后台刷新，不阻塞当前请求）→
// 2. 同分组内后台识别已落盘且匹配同 anilistID 的 store.Binding（经清洗校验后复用，并后台预热目录）→
// 3. 短超时（associationCatalogTimeout）回源公网目录。
func (h *Handler) manualAssociation(w http.ResponseWriter, r *http.Request, files []string, anilistID int) (*store.Association, bool) {
	if raw, ok := h.catalog.detailRawCached(anilistID); ok {
		return h.associationFromCatalog(anilistID, raw), true
	}
	if a, ok := h.associationFromBindings(files, anilistID); ok {
		h.catalog.warmDetail(anilistID)
		return a, true
	}

	fetchCtx, cancel := context.WithTimeout(r.Context(), associationCatalogTimeout)
	defer cancel()
	raw, err := h.catalog.detailRaw(fetchCtx, anilistID)
	if err != nil {
		if r.Context().Err() != nil {
			return nil, false
		}
		if errors.Is(err, context.DeadlineExceeded) {
			writeErr(w, errs.Wrap(errs.CategoryUpstream, "library.association", "读取作品目录超时，请稍后再试", "", err))
			return nil, false
		}
		writeErr(w, err)
		return nil, false
	}
	return h.associationFromCatalog(anilistID, raw), true
}

func (h *Handler) associationFromCatalog(anilistID int, raw animego.CatalogMedia) *store.Association {
	return &store.Association{
		Mode:      store.AssociationManual,
		AnilistID: anilistID,
		Title:     truncateRunes(catalogTitle(raw), maxAssocTitleRunes),
		CoverURL:  h.sanitizeAssocCover(raw.CoverImageURL),
	}
}

func (h *Handler) sanitizeAssocCover(cover string) string {
	if len(cover) > maxAssocCoverBytes || !h.remoteArt.Allowed(cover) {
		return ""
	}
	return cover
}

// associationFromBindings 从同分组已落盘的 Binding 中择优复用标题与封面：
// 要求同 anilistID 且标题非空；多条命中时优先「有合法封面 > MatchedAt 最新 > fileID 字典序」。
func (h *Handler) associationFromBindings(files []string, anilistID int) (*store.Association, bool) {
	var (
		found        bool
		bestTitle    string
		bestCover    string
		bestMatched  int64
		bestFileID   string
		bestHasCover bool
	)
	for _, fileID := range files {
		b, ok := h.deps.Store.Binding(fileID)
		if !ok || b.AnilistID != anilistID {
			continue
		}
		title := truncateRunes(strings.TrimSpace(b.Title), maxAssocTitleRunes)
		if title == "" {
			continue
		}
		cover := h.sanitizeAssocCover(b.CoverURL)
		hasCover := cover != ""
		better := !found ||
			(hasCover != bestHasCover && hasCover) ||
			(hasCover == bestHasCover && b.MatchedAt > bestMatched) ||
			(hasCover == bestHasCover && b.MatchedAt == bestMatched && fileID < bestFileID)
		if better {
			found = true
			bestTitle = title
			bestCover = cover
			bestMatched = b.MatchedAt
			bestFileID = fileID
			bestHasCover = hasCover
		}
	}
	if !found {
		return nil, false
	}
	return &store.Association{
		Mode:      store.AssociationManual,
		AnilistID: anilistID,
		Title:     bestTitle,
		CoverURL:  bestCover,
	}, true
}

func (h *Handler) applyAssociation(w http.ResponseWriter, clusterKey string, a *store.Association, files []string) {
	stored, err := h.deps.Store.ApplyAssociation(clusterKey, a, files)
	if err != nil {
		writeErr(w, errs.Wrap(errs.CategoryStorage, "library.association", "保存作品关联失败", "", err))
		return
	}
	res := associationResult{}
	if a != nil {
		res.Association = toViewAssociation(stored)
	}
	httpserver.WriteJSON(w, http.StatusOK, res)
}

// playingAny：播放器此刻是否在播分组里的某个文件。
func (h *Handler) playingAny(files []string) bool {
	if h.deps.Player == nil {
		return false
	}
	st := h.deps.Player.Status()
	return st.Playing && slices.Contains(files, st.FileID)
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
