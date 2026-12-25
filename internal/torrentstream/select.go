// 选集：从种子内的文件里挑出要播的那一集。
//
// 复用 internal/library 的解析链（决议 CQ2）：本地库与磁力用同一条链解析文件名，
// 下游的弹幕匹配、进度回写、看完同步因此完全不必区分来源，也不会因为两套启发式
// 而把同一个番分成两条剧集线。
package torrentstream

import (
	"math"
	"slices"
	"sort"
	"strings"

	errs "github.com/nagare-project/nagare/internal/errors"
	"github.com/nagare-project/nagare/internal/library"
	"github.com/nagare-project/nagare/internal/releasetitle"
)

// maxTorrentFiles 是选集阶段接受的文件数上限。
//
// 正常发布的合集在几十到几百个文件之间。种子元数据本身有 16MB 上限，所以文件数
// 并非无界，但每个文件名都要跑一遍解析链，而这一步是【握着 prepMu 同步做】的 ——
// 不设上限，一份畸形种子就能让「点了播放没反应」持续可观的时间，而那期间用户
// 连换一条资源都做不到。
const maxTorrentFiles = 4096

// extraKinds 是要从候选里剔除的花絮类型。
//
// 保留 main / sp / ova / movie / unknown：剧场版和 SP 是用户可能真想看的，
// unknown 是「解析不出类型」的兜底 —— 解析不出不等于不是正片，不能替用户丢掉。
var extraKinds = map[string]struct{}{
	"ncop": {}, "nced": {}, "menu": {}, "bonus": {}, "trailer": {},
	"interview": {}, "wp": {}, "cm": {}, "pv": {}, "commentary": {},
}

func isExtraKind(kind string) bool {
	_, ok := extraKinds[kind]
	return ok
}

// FileEntry describes a file inside a torrent for selection and subtitle matching.
// It avoids coupling selection logic to *torrent.File.
type FileEntry struct {
	Index int
	Path  string // 种子内路径，'/' 分隔
	Size  int64
}

type fileEntry = FileEntry

// Candidate represents a playable non-extra video file inside a torrent.
type Candidate struct {
	Index int
	Item  library.Item
}

type candidate = Candidate

// Selection holds the result of file selection. When Need is true, Index and Item
// are unset and the caller should present Files to the user.
type Selection struct {
	Index int
	Item  library.Item
	Files []FileChoice
	Need  bool
	// cands 是这个种子里全部可播放的候选（出错时为空）。会话留着它，合集里找上一集 / 下一集用。
	cands []Candidate
}

type selection = Selection

// Candidates returns a copy of all playable candidates found during selection.
func (s Selection) Candidates() []Candidate {
	return append([]Candidate(nil), s.cands...)
}

// SelectFile chooses which file in entries to play according to req.
func SelectFile(entries []FileEntry, req PrepareRequest) (Selection, error) {
	if len(entries) > maxTorrentFiles {
		return Selection{}, errs.New(errs.CategoryInput, "torrentstream.select",
			"这条资源的文件数异常，可能不是正常的影视发布", "换一条资源试试")
	}
	cands, videoCount := buildCandidates(entries)
	if req.SeasonHint > 0 && req.FileIndex < 0 && len(cands) > 0 {
		// 全集的插件下标可能指向另一季，必须由季号和集号唯一确定。
		req.SuggestedFileIndex = nil
		scoped := seasonCandidates(cands, req.SeasonHint)
		if len(scoped) > 0 {
			sel, err := chooseFile(scoped, videoCount, req)
			if err != nil {
				return selection{}, err
			}
			if !sel.Need {
				sel.cands = scoped
				return sel, nil
			}
		}
		return selection{Need: true, Files: toChoices(cands)}, nil
	}
	sel, err := chooseFile(cands, videoCount, req)
	if err != nil {
		return Selection{}, err
	}
	sel.cands = cands
	return sel, nil
}

// 单季包可以只标集号。存在其他季时，目录和文件名必须能明确归属到目标季。
func seasonCandidates(cands []candidate, season int) []candidate {
	var marked []candidate
	foreign := false
	for _, c := range cands {
		match := false
		for _, part := range strings.FieldsFunc(c.Item.RelativePath, func(r rune) bool { return r == '/' || r == '\\' }) {
			n := library.ParseSeason(part)
			if n == nil {
				continue
			}
			if *n != season {
				foreign = true
				match = false
				break
			}
			match = true
		}
		if match {
			marked = append(marked, c)
		}
	}
	if !foreign {
		return cands
	}
	return marked
}

// selectFile 按「过滤 → 手选 → 插件指明 → 唯一 → 集号命中 → 交给用户」决定播哪个文件。
func selectFile(entries []fileEntry, req PrepareRequest) (selection, error) {
	return SelectFile(entries, req)
}

// chooseFile 是 selectFile 去掉解析之后的那一半：在候选里挑要播的那一个。
func chooseFile(cands []candidate, videoCount int, req PrepareRequest) (selection, error) {
	if videoCount == 0 {
		return selection{}, errs.New(errs.CategoryInput, "torrentstream.select",
			"这条资源里没有可播放的视频文件", "换一条资源试试")
	}
	if len(cands) == 0 {
		// 有视频但全被判成花絮。与「压根没有视频」是两种失败，
		// 用户的下一步动作也不同，不能合并成一条提示。
		return selection{}, errs.New(errs.CategoryInput, "torrentstream.select",
			"这条资源里只有 OP/ED/特典之类的花絮", "换一条包含正片的资源")
	}

	// 用户已经手选过：只接受候选列表里给出过的下标。
	if req.FileIndex >= 0 {
		for _, c := range cands {
			if c.Index == req.FileIndex {
				return selection{Index: c.Index, Item: c.Item}, nil
			}
		}
		return selection{}, errs.New(errs.CategoryInput, "torrentstream.select",
			"选中的文件不在这条资源里", "重新打开选集列表再选一次")
	}

	// 来源插件指明的文件：在候选里就用它；不在（被认成花絮、下标越界）就当没给，照常往下选 ——
	// 用户从没见过选集列表，不能拿「选中的文件不在这条资源里」去回他。
	if suggested := req.SuggestedFileIndex; suggested != nil {
		for _, c := range cands {
			if c.Index == *suggested {
				return selection{Index: c.Index, Item: c.Item}, nil
			}
		}
	}

	hints := episodeHints(req)
	if len(cands) == 1 && len(hints) == 0 {
		return selection{Index: cands[0].Index, Item: cands[0].Item}, nil
	}

	// 集号命中且【唯一】才自动选。多个命中说明种子里同一集有多个版本
	// （不同分辨率/字幕组），或者同一集按季编号与连续编号各有一份 ——
	// 替用户猜一个不如让用户自己挑。
	if len(hints) > 0 {
		var matched []candidate
		for _, c := range cands {
			if c.Item.Episode != nil && slices.Contains(hints, *c.Item.Episode) {
				matched = append(matched, c)
			}
		}
		if len(matched) == 1 {
			return selection{Index: matched[0].Index, Item: matched[0].Item}, nil
		}
	}

	return selection{Need: true, Files: toChoices(cands)}, nil
}

// buildCandidates 走解析链，返回排除花絮后的候选与「视频文件总数」。
// 两个返回值分开是为了区分「没有视频」与「视频全是花絮」这两种失败。
func buildCandidates(entries []fileEntry) (cands []candidate, videoCount int) {
	srcs := make([]library.SourceFile, 0, len(entries))
	indexByPath := make(map[string]int, len(entries))
	for _, e := range entries {
		srcs = append(srcs, library.SourceFile{RelPath: e.Path, Size: e.Size})
		indexByPath[e.Path] = e.Index
	}
	// BuildItems 顺带做掉非视频过滤、集号/标题/字幕组派生，并按集号排序
	// （无集号排最后，同集号保持种子内原有顺序）。
	items := library.BuildItems(srcs)
	videoCount = len(items)

	cands = make([]candidate, 0, len(items))
	for _, it := range items {
		if isExtraKind(it.ParsedKind) {
			continue
		}
		idx, ok := indexByPath[it.RelativePath]
		if !ok {
			continue
		}
		cands = append(cands, candidate{Index: idx, Item: it})
	}
	// BuildItems 只按集号排序，同集号那一档保持种子内的原始顺序。合集里同集号
	// 有多个文件是常事（多分辨率、多语种、简繁双版本），那时种子内顺序毫无意义，
	// 再按文件名自然序定一次，选集弹窗里的次序才稳定且符合直觉。
	sort.SliceStable(cands, func(i, j int) bool {
		ei, ej := episodeOrLast(cands[i].Item.Episode), episodeOrLast(cands[j].Item.Episode)
		if ei != ej {
			return ei < ej
		}
		return library.CompareFileNames(cands[i].Item.FileName, cands[j].Item.FileName) < 0
	})
	return cands, videoCount
}

// episodeOrLast 把「没有集号」排到最后（与 library.BuildItems 的哨兵语义一致）。
func episodeOrLast(ep *int) int {
	if ep == nil {
		return math.MaxInt
	}
	return *ep
}

// episodeHints 是用来自动选文件的集号：调用方给的集号，连同它在跨季连续编号下的另一种
// 写法（第二季第 3 集在合集里可能叫 15）。调用方没给就从搜索结果标题派生 —— 但合集标题
// 一律不派生：解析链会把「[01-28]」读成第 1 集、「全12集」读成第 12 集，自动选中的就是
// 一个用户从没点过的文件，播完还会把那一集记成看过。
func episodeHints(req PrepareRequest) []int {
	if req.EpisodeHint > 0 {
		hints := []int{req.EpisodeHint}
		if req.AltEpisodeHint > 0 && req.AltEpisodeHint != req.EpisodeHint {
			hints = append(hints, req.AltEpisodeHint)
		}
		return hints
	}
	if req.Title == "" || releasetitle.IsBatch(req.Title) {
		return nil
	}
	if n := library.ParseEpisodeNumber(req.Title); n != nil {
		return []int{*n}
	}
	return nil
}

func toChoices(cands []candidate) []FileChoice {
	out := make([]FileChoice, 0, len(cands))
	for _, c := range cands {
		out = append(out, FileChoice{
			Index:   c.Index,
			Name:    c.Item.FileName,
			Path:    c.Item.RelativePath,
			Size:    c.Item.Size,
			Episode: c.Item.Episode,
		})
	}
	return out
}
