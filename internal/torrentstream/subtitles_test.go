package torrentstream

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/library"
)

func buildVideoItem(path string) library.Item {
	items := library.BuildItems([]library.SourceFile{{RelPath: path, Size: 500 << 20}})
	if len(items) == 1 {
		return items[0]
	}
	return library.Item{RelativePath: path, FileName: filepath.Base(path), Size: 500 << 20}
}

func entryPaths(entries []fileEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Path
	}
	return out
}

func TestSelectSidecarSubtitles(t *testing.T) {
	const subSize = 48 << 10
	const vidSize = 500 << 20

	tests := []struct {
		name       string
		videoIndex int
		entries    []fileEntry
		wantPaths  []string
	}{
		{
			name:       "SC 与 TC 成对存在时简体在前繁体在后并排除外语",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/[Sub] Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/[Sub] Ep01.tc.ass", Size: subSize},
				{Index: 2, Path: "Show/[Sub] Ep01.eng.ass", Size: subSize},
				{Index: 3, Path: "Show/[Sub] Ep01.sc.ass", Size: subSize},
				{Index: 4, Path: "Show/[Sub] Ep01.jpn.srt", Size: subSize},
			},
			wantPaths: []string{
				"Show/[Sub] Ep01.sc.ass",
				"Show/[Sub] Ep01.tc.ass",
			},
		},
		{
			name:       "BCP47 标签 zh-Hans 与 zh-Hant",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "[Sub] Show - 01.mkv", Size: vidSize},
				{Index: 1, Path: "[Sub] Show - 01.zh-Hant.ass", Size: subSize},
				{Index: 2, Path: "[Sub] Show - 01.zh-Hans.ass", Size: subSize},
			},
			wantPaths: []string{
				"[Sub] Show - 01.zh-Hans.ass",
				"[Sub] Show - 01.zh-Hant.ass",
			},
		},
		{
			name:       "zh_CN 与 zh_HK 及 CHS/CHT/GB/BIG5",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01.zh_HK.srt", Size: subSize},
				{Index: 2, Path: "Show/Ep01.BIG5.ass", Size: subSize},
				{Index: 3, Path: "Show/Ep01.zh_CN.srt", Size: subSize},
				{Index: 4, Path: "Show/Ep01.CHS.ass", Size: subSize},
			},
			wantPaths: []string{
				"Show/Ep01.CHS.ass",
				"Show/Ep01.BIG5.ass",
			},
		},
		{
			name:       "中文括号标签简日与繁日",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "[Grp] Show - 01 [1080p].mkv", Size: vidSize},
				{Index: 1, Path: "[Grp] Show - 01 [1080p] [繁日].ass", Size: subSize},
				{Index: 2, Path: "[Grp] Show - 01 [1080p] [简日].ass", Size: subSize},
			},
			wantPaths: []string{
				"[Grp] Show - 01 [1080p] [简日].ass",
				"[Grp] Show - 01 [1080p] [繁日].ass",
			},
		},
		{
			name:       "仅繁体字幕存在",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01.CHT.ass", Size: subSize},
				{Index: 2, Path: "Show/Ep01.eng.ass", Size: subSize},
			},
			wantPaths: []string{"Show/Ep01.CHT.ass"},
		},
		{
			name:       "仅简体字幕存在",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01.GB.ass", Size: subSize},
			},
			wantPaths: []string{"Show/Ep01.GB.ass"},
		},
		{
			name:       "简繁标记归入简体且双语标签不被外语词覆盖",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01 [简繁].ass", Size: subSize},
				{Index: 2, Path: "Show/Ep01.CHT_JP.ass", Size: subSize},
			},
			wantPaths: []string{
				"Show/Ep01 [简繁].ass",
				"Show/Ep01.CHT_JP.ass",
			},
		},
		{
			name:       "无简繁时退回通用中文优先于中性",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01.ass", Size: subSize},
				{Index: 2, Path: "Show/Ep01.chi.srt", Size: subSize},
			},
			wantPaths: []string{"Show/Ep01.chi.srt"},
		},
		{
			name:       "仅语言中性字幕时正常选中",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "[Group] Show - 01.mkv", Size: vidSize},
				{Index: 1, Path: "[Group] Show - 01.ass", Size: subSize},
			},
			wantPaths: []string{"[Group] Show - 01.ass"},
		},
		{
			name:       "仅外语字幕时全部排除",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "[Group] Show - 01.mkv", Size: vidSize},
				{Index: 1, Path: "[Group] Show - 01.eng.ass", Size: subSize},
				{Index: 2, Path: "[Group] Show - 01.jpn.ass", Size: subSize},
				{Index: 3, Path: "[Group] Show - 01.en.srt", Size: subSize},
				{Index: 4, Path: "[Group] Show - 01.fre.ass", Size: subSize},
			},
			wantPaths: nil,
		},
		{
			name:       "词边界安全：school/disc/match/繁華街 不误判为简繁",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "[Group] School Disc Match 繁華街 - 01.mkv", Size: vidSize},
				{Index: 1, Path: "[Group] School Disc Match 繁華街 - 01.ass", Size: subSize},
			},
			wantPaths: []string{"[Group] School Disc Match 繁華街 - 01.ass"},
		},
		{
			name:       "词边界安全：标题含英文短词 ID/En 的中性字幕不被误判为外语",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "[Sub] ID Invaded En - 01 [1080p].mkv", Size: vidSize},
				{Index: 1, Path: "[Sub] ID Invaded En - 01 [1080p].ass", Size: subSize},
				{Index: 2, Path: "[Sub] ID Invaded En - 01 [1080p].en.ass", Size: subSize},
			},
			wantPaths: []string{"[Sub] ID Invaded En - 01 [1080p].ass"},
		},
		{
			name:       "格式优先级 ass > ssa > srt > vtt，忽略 sup",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01.sc.vtt", Size: subSize},
				{Index: 2, Path: "Show/Ep01.sc.srt", Size: subSize},
				{Index: 3, Path: "Show/Ep01.sc.ssa", Size: subSize},
				{Index: 4, Path: "Show/Ep01.sc.ass", Size: subSize},
				{Index: 5, Path: "Show/Ep01.tc.sup", Size: subSize},
				{Index: 6, Path: "Show/Ep01.tc.srt", Size: subSize},
				{Index: 7, Path: "Show/Ep01.tc.ssa", Size: subSize},
			},
			wantPaths: []string{
				"Show/Ep01.sc.ass",
				"Show/Ep01.tc.ssa",
			},
		},
		{
			name:       "多集与 Subs/字幕 子目录按集号匹配且优先同目录",
			videoIndex: 1,
			entries: []fileEntry{
				{Index: 0, Path: "Show/[Grp] Anime - 01 [1080p].mkv", Size: vidSize},
				{Index: 1, Path: "Show/[Grp] Anime - 02 [1080p].mkv", Size: vidSize},
				{Index: 2, Path: "Show/Subs/[Grp] Anime - 01 [CHS].ass", Size: subSize},
				{Index: 3, Path: "Show/Subs/[Grp] Anime - 02 [CHS].ass", Size: subSize},
				{Index: 4, Path: "Show/字幕/[Grp] Anime - 02 [CHT].ass", Size: subSize},
				{Index: 5, Path: "Show/[Grp] Anime - 02 [1080p].sc.srt", Size: subSize},
			},
			wantPaths: []string{
				// 同目录优于子目录（即使同目录是 .srt）
				"Show/[Grp] Anime - 02 [1080p].sc.srt",
				"Show/字幕/[Grp] Anime - 02 [CHT].ass",
			},
		},
		{
			name:       "子目录按语言分类 Subs/SC 与 Subs/TC",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/[Grp] Anime - 01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Subs/TC/[Grp] Anime - 01.ass", Size: subSize},
				{Index: 2, Path: "Show/Subs/SC/[Grp] Anime - 01.ass", Size: subSize},
				{Index: 3, Path: "Show/Subs/English/[Grp] Anime - 01.ass", Size: subSize},
			},
			wantPaths: []string{
				"Show/Subs/SC/[Grp] Anime - 01.ass",
				"Show/Subs/TC/[Grp] Anime - 01.ass",
			},
		},
		{
			name:       "同级 Subs 目录配对且多季不混季",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Season 1/[Grp] Anime S01E01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Season 2/[Grp] Anime S02E01.mkv", Size: vidSize},
				{Index: 2, Path: "Show/Season 2/[Grp] Anime S02E01.sc.ass", Size: subSize},
				{Index: 3, Path: "Show/Subs/Season 2/[Grp] Anime - 01.sc.ass", Size: subSize},
				{Index: 4, Path: "Show/Subs/Season 1/[Grp] Anime - 01.sc.ass", Size: subSize},
				{Index: 5, Path: "Show/Subs/Season 1/[Grp] Anime - 01.tc.ass", Size: subSize},
			},
			wantPaths: []string{
				"Show/Subs/Season 1/[Grp] Anime - 01.sc.ass",
				"Show/Subs/Season 1/[Grp] Anime - 01.tc.ass",
			},
		},
		{
			name:       "不同季同 basename 在普通目录间绝不跨目录错配",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Season 1/01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Season 2/01.mkv", Size: vidSize},
				{Index: 2, Path: "Show/Season 2/01.sc.ass", Size: subSize},
			},
			wantPaths: nil,
		},
		{
			name:       "正片集号不误配花絮字幕",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/[Grp] Anime - 01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/[Grp] Anime - NCOP01.sc.ass", Size: subSize},
			},
			wantPaths: nil,
		},
		{
			name:       "体积守卫：空文件与超过 20MiB 文件跳过，恰好 20MiB 允许",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Show/Ep01.mkv", Size: vidSize},
				{Index: 1, Path: "Show/Ep01.sc.ass", Size: 0},
				{Index: 2, Path: "Show/Ep01.sc.srt", Size: maxSidecarSubtitleBytes + 1},
				{Index: 3, Path: "Show/Ep01.tc.ass", Size: maxSidecarSubtitleBytes},
			},
			wantPaths: []string{"Show/Ep01.tc.ass"},
		},
		{
			name:       "无集号剧场版按前缀匹配",
			videoIndex: 0,
			entries: []fileEntry{
				{Index: 0, Path: "Movie/[Grp] Your Name [BDRip].mkv", Size: vidSize},
				{Index: 1, Path: "Movie/[Grp] Your Name [BDRip].zh-Hans.ass", Size: subSize},
				{Index: 2, Path: "Movie/[Grp] Your Name [BDRip].zh-Hant.ass", Size: subSize},
			},
			wantPaths: []string{
				"Movie/[Grp] Your Name [BDRip].zh-Hans.ass",
				"Movie/[Grp] Your Name [BDRip].zh-Hant.ass",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			item := buildVideoItem(tc.entries[tc.videoIndex].Path)
			got := selectSidecarSubtitles(tc.entries, tc.videoIndex, item)
			assert.Equal(t, tc.wantPaths, entryPaths(got))
		})
	}
}

func TestClassifyTextBoundaries(t *testing.T) {
	tests := []struct {
		text string
		want subLang
	}{
		{"sc", subLangSC},
		{"CHS", subLangSC},
		{"zh-Hans", subLangSC},
		{"zh_CN", subLangSC},
		{"gb", subLangSC},
		{"简体", subLangSC},
		{"简日", subLangSC},
		{"简繁", subLangSC},
		{"[简]", subLangSC},
		{"tc", subLangTC},
		{"CHT", subLangTC},
		{"zh-Hant", subLangTC},
		{"zh_TW", subLangTC},
		{"zh-HK", subLangTC},
		{"BIG5", subLangTC},
		{"繁體", subLangTC},
		{"繁日", subLangTC},
		{"[繁]", subLangTC},
		{"zh", subLangZH},
		{"chi", subLangZH},
		{"双语", subLangZH},
		{"eng", subLangOther},
		{"jpn", subLangOther},
		{"en", subLangOther},
		{"ja", subLangOther},
		{"school", subLangNeutral},
		{"disc", subLangNeutral},
		{"match", subLangNeutral},
		{"10gb", subLangNeutral},
		{"繁華街", subLangNeutral},
		{"简单", subLangNeutral},
		{"CHS&JPN", subLangSC},
		{"CHT+ENG", subLangTC},
	}
	for _, tc := range tests {
		t.Run(tc.text, func(t *testing.T) {
			assert.Equal(t, tc.want, classifyText(tc.text, true))
		})
	}
}

func TestSanitizeSubtitleFilename(t *testing.T) {
	used := map[string]bool{}

	tests := []struct {
		name  string
		raw   string
		index int
		check func(t *testing.T, got string)
	}{
		{
			name:  "路径穿越正斜杠被剥离为单层安全名",
			raw:   "../../../etc/passwd.sc.ass",
			index: 1,
			check: func(t *testing.T, got string) {
				assert.Equal(t, "passwd.sc.ass", got)
				assert.NotContains(t, got, "/")
				assert.NotContains(t, got, "..")
			},
		},
		{
			name:  "路径穿越反斜杠被剥离",
			raw:   `..\..\Windows\System32\evil.tc.srt`,
			index: 2,
			check: func(t *testing.T, got string) {
				assert.Equal(t, "evil.tc.srt", got)
				assert.NotContains(t, got, `\`)
			},
		},
		{
			name:  "非法字符与控制字符与双点被清洗",
			raw:   "Subs/a..b\x00c:d*e?.sc.ass",
			index: 3,
			check: func(t *testing.T, got string) {
				assert.Equal(t, "a_bc_d_e_.sc.ass", got)
				assert.NotContains(t, got, "..")
				assert.NotContains(t, got, "\x00")
			},
		},
		{
			name:  "裸扩展名回退为安全序号名",
			raw:   ".ass",
			index: 4,
			check: func(t *testing.T, got string) {
				assert.Equal(t, "sub-4.ass", got)
			},
		},
		{
			name:  "超长 CJK 文件名按 UTF-8 字节截断并在重名碰撞后仍不超过 255 字节",
			raw:   "Subs/SC/" + strings.Repeat("あ", 200) + ".ass",
			index: 5,
			check: func(t *testing.T, got string) {
				assert.True(t, strings.HasSuffix(got, ".ass"))
				assert.True(t, utf8.ValidString(got))
				assert.LessOrEqual(t, len(got), 255)
				assert.LessOrEqual(t, len(got), maxSubtitleStemBytes+len(".ass"))

				dup := sanitizeSubtitleFilename("Subs/TC/"+strings.Repeat("あ", 200)+".ass", 4095, used)
				assert.NotEqual(t, got, dup)
				assert.True(t, strings.HasSuffix(dup, ".ass"))
				assert.True(t, utf8.ValidString(dup))
				assert.LessOrEqual(t, len(dup), 255)
			},
		},
		{
			name:  "超长 4 字节 UTF-8 文件名截断保持合法 UTF-8 且不超过 255 字节",
			raw:   strings.Repeat("𠀀", 120) + ".srt",
			index: 8,
			check: func(t *testing.T, got string) {
				assert.True(t, strings.HasSuffix(got, ".srt"))
				assert.True(t, utf8.ValidString(got))
				assert.LessOrEqual(t, len(got), 255)
			},
		},
		{
			name:  "重名文件自动加下标前缀区分（含大小写冲突）",
			raw:   "Subs/SC/01.ass",
			index: 6,
			check: func(t *testing.T, got string) {
				assert.Equal(t, "01.ass", got)
				dup := sanitizeSubtitleFilename("Subs/TC/01.ASS", 7, used)
				assert.Equal(t, "7_01.ass", dup)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeSubtitleFilename(tc.raw, tc.index, used)
			tc.check(t, got)
		})
	}
}

func TestWriteSubtitleAtomically(t *testing.T) {
	dir := t.TempDir()
	content := []byte("[Script Info]\nTitle: Test\n")

	dest, err := writeSubtitleAtomically(dir, "ep01.sc.ass", content)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "ep01.sc.ass"), dest)

	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, content, got)

	if runtime.GOOS != "windows" {
		fi, err := os.Stat(dest)
		require.NoError(t, err)
		assert.Equal(t, sidecarSubtitleFilePerm, fi.Mode().Perm())
	}

	_, err = writeSubtitleAtomically(dir, "../escape.ass", content)
	require.Error(t, err)
	_, err = writeSubtitleAtomically(dir, "sub/escape.ass", content)
	require.Error(t, err)
}

func TestPickSidecarSubtitles(t *testing.T) {
	const subSize = 48 << 10
	const vidSize = 500 << 20
	entries := []FileEntry{
		{Index: 0, Path: "Show/[Sub] Ep01.mkv", Size: vidSize},
		{Index: 1, Path: "Show/[Sub] Ep01.tc.ass", Size: subSize},
		{Index: 2, Path: "Show/[Sub] Ep01.eng.ass", Size: subSize},
		{Index: 3, Path: "Show/[Sub] Ep01.sc.ass", Size: subSize},
	}
	assert.Equal(t, []int{3, 1}, PickSidecarSubtitles(entries, 0))
	assert.Nil(t, PickSidecarSubtitles(entries, 99))
}
