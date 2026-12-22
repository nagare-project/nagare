// 外挂字幕自动发现与下载：从同一个种子里挑出匹配当前视频的简/繁中文字幕并落盘到缓存目录，
// 交给 mpv 挂载（简体优先，繁体次之；没有简繁标记时退回到通用中文或语言中性字幕）。
//
// 下载安排在起播门槛放行（openGate）之后，绝不拖慢 8MB 起播缓冲；任何读取或落盘失败
// 都只记日志并跳过该条字幕，绝不阻塞或中断视频播放。
package torrentstream

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anacrolix/torrent"
	"golang.org/x/text/unicode/norm"

	"github.com/nagare-project/nagare/internal/library"
)

const (
	// maxSidecarSubtitleBytes 是单个外挂字幕文件的大小上限（20 MiB）。
	// 正常 ASS/SRT 字幕在几十 KB 到数 MB 之间；超过此上限的多半是畸形文件或误命名的大文件，直接跳过。
	maxSidecarSubtitleBytes int64 = 20 << 20

	// sidecarSubtitleDir 是缓存目录下存放外挂字幕的子目录名。
	// 位于 Engine.cacheDir 内，Stop()/Close() 的 purgeCache 会一并清理干净。
	sidecarSubtitleDir = "nagare-subs"

	// sidecarSubtitleFilePerm 是落盘字幕文件的权限（与缓存目录一样仅当前用户可读）。
	sidecarSubtitleFilePerm fs.FileMode = 0o600

	// maxSubtitleStemBytes 限制落盘字幕文件名主干的 UTF-8 字节数（在 rune 边界截断），
	// 为重名前缀与扩展名留足余量，确保最终文件名在 Linux/macOS/Windows 上均不超过 255 字节 NAME_MAX。
	maxSubtitleStemBytes = 180
)

// sidecarSubtitleTimeout 是单次播放/换集拉取匹配外挂字幕的总超时。
// 做成变量是为了让测试能把它调短，生产路径不改这个值。
var sidecarSubtitleTimeout = 5 * time.Second

type subLang int

const (
	subLangNeutral subLang = iota
	subLangSC
	subLangTC
	subLangZH
	subLangOther
)

// 单个汉字「简」「繁」只在被分隔符独立包裹时才作语言标记，避免误伤日文/中文作品标题
// （如「繁華街」「简单」）。
var (
	standaloneSimpleRE = regexp.MustCompile(`(?:^|[.\s_\-\[\(【（&+/])(?:简|簡)(?:$|[.\s_\-\]\)】）&+/])`)
	standaloneTradRE   = regexp.MustCompile(`(?:^|[.\s_\-\[\(【（&+/])繁(?:$|[.\s_\-\]\)】）&+/])`)
)

// CJK 语言关键词表：简体优先于繁体（「简繁」按需求归简体）。
var (
	scCJKKeywords = []string{
		"简体", "簡體", "简中", "簡中", "简日", "簡日", "简英", "簡英",
		"简繁", "簡繁", "日简", "日簡", "英简", "英簡", "中简", "中簡",
		"简双", "双简",
	}
	tcCJKKeywords = []string{
		"繁体", "繁體", "繁中", "繁日", "繁英", "日繁", "英繁", "中繁",
		"繁双", "繁雙",
	}
	zhCJKKeywords = []string{
		"中文", "中字", "双语", "雙語", "中日", "日中", "中英", "英中",
		"国语", "國語",
	}
	otherCJKKeywords = []string{
		"日语", "日語", "日文", "英语", "英語", "英文", "韩语", "韓語", "韩文",
	}
)

// ASCII 语言 token 表（全部按完整 ASCII 字母数字边界匹配，防止 school/disc/match 等词被误判）。
var (
	scASCIITokens = map[string]struct{}{
		"sc": {}, "chs": {}, "gb": {}, "gbk": {}, "gb2312": {}, "hans": {},
		"scjp": {}, "jpsc": {}, "chsjp": {}, "jpchs": {}, "chsjpn": {}, "jpnchs": {},
		"sceng": {}, "chseng": {},
	}
	tcASCIITokens = map[string]struct{}{
		"tc": {}, "cht": {}, "big5": {}, "hant": {},
		"tcjp": {}, "jptc": {}, "chtjp": {}, "jpcht": {}, "chtjpn": {}, "jpncht": {},
		"tceng": {}, "chteng": {},
	}
	zhASCIITokens = map[string]struct{}{
		"chi": {}, "zho": {}, "zh": {}, "cmn": {},
	}
	otherASCIITokens = map[string]struct{}{
		"eng": {}, "en": {}, "english": {},
		"jpn": {}, "ja": {}, "jp": {}, "japanese": {},
		"kor": {}, "ko": {}, "korean": {},
		"rus": {}, "ru": {}, "russian": {},
		"fre": {}, "fra": {}, "fr": {}, "french": {},
		"ger": {}, "deu": {}, "de": {}, "german": {},
		"spa": {}, "es": {}, "spanish": {},
		"ita": {}, "it": {}, "italian": {},
		"por": {}, "pt": {}, "portuguese": {},
		"ara": {}, "ar": {}, "arabic": {},
		"ind": {}, "id": {}, "indonesian": {},
		"tha": {}, "th": {}, "thai": {},
		"vie": {}, "vi": {}, "vietnamese": {},
		"pol": {}, "pl": {}, "polish": {},
	}

	genericSubtitleDirs = map[string]struct{}{
		"subs": {}, "subtitles": {}, "sub": {}, "subtitle": {},
		"字幕": {}, "外挂字幕": {}, "外掛字幕": {},
	}
)

type subtitleCandidate struct {
	entry        fileEntry
	lang         subLang
	dirRank      int // 0=同目录, 1=子字幕目录, 2=同级字幕目录
	matchRank    int // 0=精确 stem, 1=前缀 stem, 2=同集号
	titleOverlap int // 0=标题命中, 1=未确定/无标题, 2=标题不一致（仅用于同集号排序兜底）
	typePrio     int // 0=ass, 1=ssa, 2=srt, 3=vtt
}

// PickSidecarSubtitles selects matching sidecar subtitle indices for videoIndex
// in mpv mount priority order (SC, TC, then generic ZH or neutral fallback).
func PickSidecarSubtitles(entries []FileEntry, videoIndex int) []int {
	var target *FileEntry
	for i := range entries {
		if entries[i].Index == videoIndex {
			target = &entries[i]
			break
		}
	}
	if target == nil {
		return nil
	}
	var videoItem library.Item
	if items := library.BuildItems([]library.SourceFile{{RelPath: target.Path, Size: target.Size}}); len(items) == 1 {
		videoItem = items[0]
	} else {
		norm := normalizeTorrentPath(target.Path)
		base := path.Base(norm)
		videoItem = library.Item{
			RelativePath: target.Path,
			FileName:     base,
			Size:         target.Size,
			Episode:      library.ParseEpisodeNumber(base),
			ParsedKind:   library.ParseEpisodeKind(base),
		}
	}
	picked := selectSidecarSubtitles(entries, videoIndex, videoItem)
	if len(picked) == 0 {
		return nil
	}
	indices := make([]int, len(picked))
	for i, e := range picked {
		indices[i] = e.Index
	}
	return indices
}

// selectSidecarSubtitles 从种子文件列表里挑出与当前视频匹配的外挂字幕。
// 返回顺序即 mpv 挂载优先级：若存在简/繁字幕，简体在前、繁体在后；
// 若均不存在，退回到最佳通用中文或语言中性字幕；永不返回显式外语字幕。
func selectSidecarSubtitles(entries []fileEntry, videoIndex int, videoItem library.Item) []fileEntry {
	var videoPath string
	for _, e := range entries {
		if e.Index == videoIndex {
			videoPath = e.Path
			break
		}
	}
	if videoPath == "" {
		videoPath = videoItem.RelativePath
	}
	if videoPath == "" {
		videoPath = videoItem.FileName
	}
	if videoPath == "" {
		return nil
	}

	videoPath = normalizeTorrentPath(videoPath)
	videoDir := torrentDir(videoPath)
	videoBase := path.Base(videoPath)
	videoStem := stripFileExt(videoBase)
	videoSeason := parsePathSeason(videoPath, videoBase)
	videoKeyword := strings.ToLower(strings.TrimSpace(library.ParseAnimeKeyword(videoBase)))
	videoTokenSet := asciiTokenSet(videoStem)

	var byLang [5][]subtitleCandidate
	for _, e := range entries {
		if e.Index == videoIndex {
			continue
		}
		if e.Size <= 0 || e.Size > maxSidecarSubtitleBytes {
			continue
		}
		subPath := normalizeTorrentPath(e.Path)
		subBase := path.Base(subPath)
		subType := library.SubtitleType(subBase)
		if subType == "" {
			continue
		}
		subDir := torrentDir(subPath)
		dirRank, dirLangHint, dirOK := subtitleDirRelation(videoDir, subDir)
		if !dirOK {
			continue
		}

		subStem := stripFileExt(subBase)
		subSeason := parsePathSeason(subPath, subBase)
		matchRank, suffix, matched := matchStemPrefix(videoStem, subStem)
		titleOverlap := 0

		if matched {
			// 跨到同级字幕目录时仍需防止不同季的同名文件错配（如 Season 1/01.mkv 与 Subs/Season 2/01.ass）。
			if dirRank > 0 && seasonsConflict(videoSeason, subSeason) {
				continue
			}
		} else {
			if videoItem.Episode == nil {
				continue
			}
			subEp := library.ParseEpisodeNumber(subBase)
			if subEp == nil || *subEp != *videoItem.Episode {
				continue
			}
			subKind := library.ParseEpisodeKind(subBase)
			if isExtraKind(subKind) && videoItem.ParsedKind != subKind {
				continue
			}
			if seasonsConflict(videoSeason, subSeason) {
				continue
			}
			matchRank = 2
			titleOverlap = compareTitleOverlap(videoKeyword, library.ParseAnimeKeyword(subBase))
		}

		lang := classifySubtitleLang(subStem, suffix, dirLangHint, matchRank < 2, videoTokenSet)
		if lang == subLangOther {
			continue
		}

		byLang[lang] = append(byLang[lang], subtitleCandidate{
			entry:        e,
			lang:         lang,
			dirRank:      dirRank,
			matchRank:    matchRank,
			titleOverlap: titleOverlap,
			typePrio:     subtitleTypePriority(subType),
		})
	}

	pickBest := func(list []subtitleCandidate) (fileEntry, bool) {
		if len(list) == 0 {
			return fileEntry{}, false
		}
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.dirRank != b.dirRank {
				return a.dirRank < b.dirRank
			}
			if a.matchRank != b.matchRank {
				return a.matchRank < b.matchRank
			}
			if a.titleOverlap != b.titleOverlap {
				return a.titleOverlap < b.titleOverlap
			}
			if a.typePrio != b.typePrio {
				return a.typePrio < b.typePrio
			}
			return a.entry.Index < b.entry.Index
		})
		return list[0].entry, true
	}

	var out []fileEntry
	if sc, ok := pickBest(byLang[subLangSC]); ok {
		out = append(out, sc)
	}
	if tc, ok := pickBest(byLang[subLangTC]); ok {
		out = append(out, tc)
	}
	if len(out) > 0 {
		return out
	}
	if zh, ok := pickBest(byLang[subLangZH]); ok {
		return []fileEntry{zh}
	}
	if neutral, ok := pickBest(byLang[subLangNeutral]); ok {
		return []fileEntry{neutral}
	}
	return nil
}

// subtitleTypePriority 对齐 library.PairSubtitles：ass > ssa > srt > vtt。
func subtitleTypePriority(t string) int {
	switch t {
	case "ass":
		return 0
	case "ssa":
		return 1
	case "srt":
		return 2
	case "vtt":
		return 3
	default:
		return 9
	}
}

func normalizeTorrentPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean(p)
	if p == "." || p == "/" {
		return ""
	}
	return strings.TrimPrefix(p, "/")
}

func torrentDir(normPath string) string {
	d := path.Dir(normPath)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

func parentTorrentDir(dir string) string {
	if dir == "" {
		return ""
	}
	return torrentDir(dir)
}

func stripFileExt(name string) string {
	idx := strings.LastIndex(name, ".")
	if idx <= 0 {
		return name
	}
	return name[:idx]
}

// relSubDir 判断 subDir 是否严格位于 baseDir 之下；是则返回相对路径（不含前导斜杠）。
func relSubDir(baseDir, subDir string) (string, bool) {
	if subDir == "" || subDir == baseDir {
		return "", false
	}
	if baseDir == "" {
		return subDir, true
	}
	prefix := baseDir + "/"
	if !strings.HasPrefix(subDir, prefix) {
		return "", false
	}
	return strings.TrimPrefix(subDir, prefix), true
}

func isGenericSubtitleDir(seg string) bool {
	_, ok := genericSubtitleDirs[strings.ToLower(strings.TrimSpace(seg))]
	return ok
}

func isLangFolderSegment(seg string) bool {
	return classifyText(seg, false) != subLangNeutral
}

// subtitleDirRelation 判断字幕目录与视频目录的关系：
//   - 0：同目录
//   - 1：视频目录下的字幕/语言子目录（如 Subs/、字幕/、SC/）
//   - 2：视频目录的同级字幕目录（如 Video/01.mkv 配 Subs/01.ass）
//
// 同时返回可用于语言分类的相对子目录提示（已剔除 Subs/字幕 等通用目录名）。
func subtitleDirRelation(videoDir, subDir string) (rank int, langHint string, ok bool) {
	if subDir == videoDir {
		return 0, "", true
	}
	if rel, under := relSubDir(videoDir, subDir); under {
		segs := strings.Split(rel, "/")
		if isGenericSubtitleDir(segs[0]) || isLangFolderSegment(segs[0]) {
			return 1, nonGenericDirHint(segs), true
		}
	}
	if videoDir != "" {
		parent := parentTorrentDir(videoDir)
		if rel, under := relSubDir(parent, subDir); under {
			segs := strings.Split(rel, "/")
			if isGenericSubtitleDir(segs[0]) {
				return 2, nonGenericDirHint(segs), true
			}
		}
	}
	return 0, "", false
}

func nonGenericDirHint(segs []string) string {
	var parts []string
	for _, s := range segs {
		if !isGenericSubtitleDir(s) {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

func isStemPrefixSep(r rune) bool {
	switch r {
	case '.', '_', '-', ' ', '[', '(', '【', '（':
		return true
	default:
		return false
	}
}

// matchStemPrefix 检查字幕主干是否与视频主干精确匹配或合法分隔符前缀匹配。
// 使用 NFC 归一化后逐 rune 忽略大小写比对，避免字节偏移错位。
func matchStemPrefix(videoStem, subStem string) (matchRank int, suffix string, ok bool) {
	vr := []rune(norm.NFC.String(videoStem))
	sr := []rune(norm.NFC.String(subStem))
	if len(vr) == 0 || len(sr) < len(vr) {
		return 0, "", false
	}
	for i := range vr {
		if unicode.ToLower(vr[i]) != unicode.ToLower(sr[i]) {
			return 0, "", false
		}
	}
	if len(sr) == len(vr) {
		return 0, "", true
	}
	if isStemPrefixSep(sr[len(vr)]) {
		return 1, string(sr[len(vr):]), true
	}
	return 0, "", false
}

func parsePathSeason(normPath, baseName string) *int {
	if s := library.ParseSeason(baseName); s != nil {
		return s
	}
	// 文件名没带季号时，再看所在目录路径（如 Season 2/01.mkv 或 Subs/Season 2/01.ass）。
	if dir := torrentDir(normPath); dir != "" {
		return library.ParseSeason(dir)
	}
	return nil
}

func seasonsConflict(a, b *int) bool {
	return a != nil && b != nil && *a != *b
}

func compareTitleOverlap(videoKW, subKW string) int {
	subKW = strings.ToLower(strings.TrimSpace(subKW))
	if videoKW == "" || subKW == "" {
		return 1
	}
	if videoKW == subKW || strings.Contains(videoKW, subKW) || strings.Contains(subKW, videoKW) {
		return 0
	}
	return 2
}

// classifySubtitleLang 判定字幕语言。
//
// 为避免把动画标题中的英文短词（如 "ID Invaded" 的 ID、"En En no Shouboutai" 的 En）
// 误判为外语字幕：
//   - 前缀匹配时优先看视频主干之后的后缀与目录提示；
//   - 集号匹配时，外语标记只在「字幕独有 token / 末尾语言段 / 目录提示」里检测；
//   - 中文字幕标记（SC/TC/ZH）始终优先于外语标记（确保 CHS&JPN / 简日 等双语字幕归入中文）。
func classifySubtitleLang(subStem, suffix, dirLangHint string, isPrefixMatch bool, videoTokenSet map[string]struct{}) subLang {
	if isPrefixMatch {
		extra := strings.TrimSpace(suffix + " " + dirLangHint)
		if extra != "" {
			if lang := classifyText(extra, true); lang != subLangNeutral {
				return lang
			}
		}
		// 后缀没有语言标签（例如视频和字幕主干都带 [CHS]），仅回退检查中文标记，不触发外语排除。
		return classifyText(subStem, false)
	}

	// 同集号匹配：先看目录提示与字幕完整主干的中文标记（中文优先于外语）。
	if dirLangHint != "" {
		if lang := classifyText(dirLangHint, false); lang != subLangNeutral {
			return lang
		}
	}
	if lang := classifyText(subStem, false); lang != subLangNeutral {
		return lang
	}

	// 再看是否属于显式外语字幕：检查目录提示、字幕末尾语言段以及字幕相对视频新增的 token。
	if dirLangHint != "" && classifyText(dirLangHint, true) == subLangOther {
		return subLangOther
	}
	if hasOtherCJK(subStem) {
		return subLangOther
	}
	// 末尾紧邻扩展名前的段（如 ".en"、".eng"、"[jpn]"）直接视为显式语言标注。
	if tail := trailingLangSegment(subStem); tail != "" && classifyText(tail, true) == subLangOther {
		return subLangOther
	}
	for _, tok := range extractASCIITokens(subStem) {
		if _, inVideo := videoTokenSet[tok]; inVideo {
			continue
		}
		if _, isOther := otherASCIITokens[tok]; isOther {
			return subLangOther
		}
	}
	return subLangNeutral
}

func trailingLangSegment(stem string) string {
	s := strings.TrimSpace(stem)
	if s == "" {
		return ""
	}
	if last := s[len(s)-1]; last == ']' || last == ')' {
		open := byte('[')
		if last == ')' {
			open = '('
		}
		if idx := strings.LastIndexByte(s, open); idx >= 0 {
			return s[idx+1 : len(s)-1]
		}
	}
	if idx := strings.LastIndexAny(s, "._- "); idx >= 0 && idx+1 < len(s) {
		return s[idx+1:]
	}
	return ""
}

// classifyText 对给定文本做语言分类。allowOther 为 false 时只识别中文（SC/TC/ZH），不返回 subLangOther。
func classifyText(text string, allowOther bool) subLang {
	if text == "" {
		return subLangNeutral
	}
	tokens := extractASCIITokens(text)

	// 1. 简体中文（含 zh-hans/zh-cn 与「简繁」）
	if hasAnySubstring(text, scCJKKeywords) || hasSCTokens(tokens) || standaloneSimpleRE.MatchString(text) {
		return subLangSC
	}
	// 2. 繁体中文（含 zh-hant/zh-tw/zh-hk）
	if hasAnySubstring(text, tcCJKKeywords) || hasTCTokens(tokens) || standaloneTradRE.MatchString(text) {
		return subLangTC
	}
	// 3. 通用中文
	if hasAnySubstring(text, zhCJKKeywords) || hasAnyToken(tokens, zhASCIITokens) {
		return subLangZH
	}
	// 4. 显式非中文
	if allowOther && (hasOtherCJK(text) || hasAnyToken(tokens, otherASCIITokens)) {
		return subLangOther
	}
	return subLangNeutral
}

func hasAnySubstring(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func hasOtherCJK(s string) bool {
	return hasAnySubstring(s, otherCJKKeywords)
}

func hasSCTokens(tokens []string) bool {
	for i, tok := range tokens {
		if _, ok := scASCIITokens[tok]; ok {
			return true
		}
		if tok == "zh" && i+1 < len(tokens) {
			switch tokens[i+1] {
			case "hans", "cn", "sg", "chs":
				return true
			}
		}
	}
	return false
}

func hasTCTokens(tokens []string) bool {
	for i, tok := range tokens {
		if _, ok := tcASCIITokens[tok]; ok {
			return true
		}
		if tok == "zh" && i+1 < len(tokens) {
			switch tokens[i+1] {
			case "hant", "tw", "hk", "mo", "cht":
				return true
			}
		}
	}
	return false
}

func hasAnyToken(tokens []string, set map[string]struct{}) bool {
	for _, tok := range tokens {
		if _, ok := set[tok]; ok {
			return true
		}
	}
	return false
}

// extractASCIITokens 将文本按非 ASCII 字母数字边界切分成小写 token 列表。
func extractASCIITokens(s string) []string {
	var tokens []string
	start := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlnum {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			tokens = append(tokens, strings.ToLower(s[start:i]))
			start = -1
		}
	}
	if start >= 0 {
		tokens = append(tokens, strings.ToLower(s[start:]))
	}
	return tokens
}

func asciiTokenSet(s string) map[string]struct{} {
	toks := extractASCIITokens(s)
	out := make(map[string]struct{}, len(toks))
	for _, t := range toks {
		out[t] = struct{}{}
	}
	return out
}

// ─────────────────────────── 下载与安全落盘 ───────────────────────────

// downloadSubtitles 在起播门槛放行后拉取当前视频匹配的外挂字幕并安全落盘。
// 任意单条字幕读取或写盘失败都只记日志并跳过，绝不返回错误阻塞播放。
func (s *session) downloadSubtitles(ctx context.Context, tor *torrent.Torrent, videoIndex int, videoItem library.Item) []string {
	if tor == nil || ctx.Err() != nil || s.ctx.Err() != nil {
		return nil
	}
	files := tor.Files()
	if len(files) <= 1 {
		return nil
	}
	entries := make([]fileEntry, 0, len(files))
	for i, f := range files {
		entries = append(entries, fileEntry{Index: i, Path: f.Path(), Size: f.Length()})
	}
	picked := selectSidecarSubtitles(entries, videoIndex, videoItem)
	if len(picked) == 0 {
		return nil
	}

	subCtx, cancel := context.WithTimeout(ctx, sidecarSubtitleTimeout)
	defer cancel()
	stopWatch := context.AfterFunc(s.ctx, cancel)
	defer stopWatch()

	infohash := sanitizePathComponent(tor.InfoHash().HexString())
	if infohash == "" {
		infohash = "torrent"
	}
	subDir := filepath.Join(s.engine.cacheDir, sidecarSubtitleDir, fmt.Sprintf("%s-%d", infohash, videoIndex))

	started := time.Now()
	usedNames := make(map[string]bool, len(picked))
	var paths []string
	var dirCreated bool

	for _, entry := range picked {
		if subCtx.Err() != nil {
			log.Printf("torrent: 外挂字幕下载超时或已取消，跳过剩余 %d 条", len(picked)-len(paths))
			break
		}
		if entry.Index < 0 || entry.Index >= len(files) {
			continue
		}
		data, err := readTorrentSubtitle(subCtx, files[entry.Index])
		if err != nil {
			log.Printf("torrent: 外挂字幕读取失败，已跳过：%v", err)
			continue
		}
		// 写盘前再确认一次会话没被 Stop，尽量避免停播清目录后留残渣。
		if s.ctx.Err() != nil {
			break
		}
		if !dirCreated {
			if err := os.MkdirAll(subDir, cacheDirPerm); err != nil {
				log.Printf("torrent: 创建外挂字幕缓存目录失败，已跳过：%v", err)
				break
			}
			dirCreated = true
		}
		safeName := sanitizeSubtitleFilename(entry.Path, entry.Index, usedNames)
		destPath, err := writeSubtitleAtomically(subDir, safeName, data)
		if err != nil {
			log.Printf("torrent: 外挂字幕落盘失败，已跳过：%v", err)
			continue
		}
		if s.ctx.Err() != nil {
			_ = os.RemoveAll(subDir)
			return nil
		}
		paths = append(paths, destPath)
	}
	if s.ctx.Err() != nil {
		if dirCreated {
			_ = os.RemoveAll(subDir)
		}
		return nil
	}

	if len(paths) > 0 {
		log.Printf("torrent: 已下载 %d 条外挂字幕，耗时 %s",
			len(paths), time.Since(started).Round(10*time.Millisecond))
	}
	return paths
}

// readTorrentSubtitle 通过独立 reader 拉取单个字幕文件并在返回前立刻关闭 reader，
// 让 anacrolix 回收该 reader 的临时优先级而不改动任何视频文件的优先级。
func readTorrentSubtitle(ctx context.Context, f *torrent.File) ([]byte, error) {
	length := f.Length()
	if length <= 0 || length > maxSidecarSubtitleBytes {
		return nil, fmt.Errorf("subtitle size out of bounds: %d", length)
	}
	r := f.NewReader()
	defer r.Close()
	r.SetContext(ctx)
	r.SetReadahead(length)

	data, err := io.ReadAll(io.LimitReader(r, maxSidecarSubtitleBytes))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != length {
		return nil, fmt.Errorf("short read: got %d of %d bytes", len(data), length)
	}
	return data, nil
}

// sanitizeSubtitleFilename 将种子内的字幕路径清洗为绝对安全的单层文件名，
// 防止路径穿越（../、反斜杠、绝对路径）、控制字符及跨平台非法字符，同时保留安全扩展名与语言标记。
func sanitizeSubtitleFilename(rawPath string, index int, used map[string]bool) string {
	normalized := strings.ReplaceAll(rawPath, "\\", "/")
	base := path.Base(normalized)

	ext := library.SubtitleType(base)
	if ext == "" {
		ext = "ass"
	}
	stem := stripFileExt(base)
	if strings.EqualFold(stem, "."+ext) || strings.EqualFold(stem, base) && strings.HasPrefix(base, ".") {
		stem = ""
	}

	stem = sanitizeStem(stem)
	if stem == "" {
		stem = fmt.Sprintf("sub-%d", index)
	}
	name := stem + "." + ext
	lower := strings.ToLower(name)
	if used != nil && used[lower] {
		name = fmt.Sprintf("%d_%s", index, name)
		lower = strings.ToLower(name)
		for suffix := 2; used[lower]; suffix++ {
			name = fmt.Sprintf("%d_%d_%s.%s", index, suffix, stem, ext)
			lower = strings.ToLower(name)
		}
	}
	if used != nil {
		used[lower] = true
	}
	return name
}

func sanitizeStem(stem string) string {
	var b strings.Builder
	b.Grow(min(len(stem), maxSubtitleStemBytes))
	byteCount := 0
	for _, r := range stem {
		if unicode.IsControl(r) {
			continue
		}
		outRune := r
		switch r {
		case '/', '\\', '<', '>', ':', '"', '|', '?', '*':
			outRune = '_'
		}
		n := utf8.RuneLen(outRune)
		if n < 0 {
			continue
		}
		if byteCount+n > maxSubtitleStemBytes {
			break
		}
		b.WriteRune(outRune)
		byteCount += n
	}
	cleaned := b.String()
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", "_")
	}
	cleaned = strings.Trim(cleaned, ". \t")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

func sanitizePathComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// writeSubtitleAtomically 将字幕内容以 0600 权限原子写入 subDir/fileName，并做路径边界校验。
func writeSubtitleAtomically(subDir, fileName string, data []byte) (string, error) {
	if fileName == "" || strings.ContainsAny(fileName, `/\`) || fileName == "." || fileName == ".." {
		return "", fmt.Errorf("invalid subtitle filename")
	}
	dest := filepath.Join(subDir, fileName)
	if filepath.Dir(dest) != filepath.Clean(subDir) || filepath.Base(dest) != fileName {
		return "", fmt.Errorf("subtitle path escapes cache dir")
	}

	tmp, err := os.CreateTemp(subDir, ".sub-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(sidecarSubtitleFilePerm); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return "", err
	}
	cleanup = false
	return dest, nil
}
