package danmaku

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOptionsWithDefaults(t *testing.T) {
	d := Options{}.withDefaults()
	assert.Equal(t, "PingFang SC", d.FontName)
	assert.Equal(t, 48, d.FontSize)
	assert.Equal(t, 12.0, d.ScrollDuration)
	assert.Equal(t, 5.0, d.StillDuration)
	assert.Equal(t, 0.75, d.Opacity)
	assert.Equal(t, 0.72, d.DisplayRatio)

	odd := Options{FontName: "My,Font", FontSize: -1, Opacity: 3, DisplayRatio: -2}.withDefaults()
	assert.Equal(t, "My Font", odd.FontName, "字体名里的逗号会破坏 Style 行，替换成空格")
	assert.Equal(t, 48, odd.FontSize)
	assert.Equal(t, 1.0, odd.Opacity)
	assert.Equal(t, 0.72, odd.DisplayRatio)
}

func TestConvertEmptyInput(t *testing.T) {
	out, st := Convert(nil, Options{})
	assert.Equal(t, Stats{}, st)
	assert.Contains(t, out, "[Script Info]")
	assert.Contains(t, out, "PlayResX: 1920")
	assert.Contains(t, out, "PlayResY: 1080")
	assert.Contains(t, out, "WrapStyle: 2")
	assert.Contains(t, out, "ScaledBorderAndShadow: yes")
	assert.Contains(t, out, "YCbCr Matrix: None")
	assert.Contains(t, out, "Style: Danmaku,PingFang SC,48,&H00FFFFFF,&H00FFFFFF,&H00000000,&H00000000,-1,0,0,0,100,100,0,0,1,1.8,0,7,0,0,0,1")
	assert.Contains(t, out, "[Events]")
	assert.Empty(t, dialogueLines(t, out))
}

func TestConvertDeterministicAndSorted(t *testing.T) {
	comments := []Comment{
		{CID: 3, P: "5,1,255", Text: "later-first"}, // 与下一条同刻，但输入序在前
		{CID: 1, P: "1,1,16777215", Text: "early"},
		{CID: 2, P: "5,1,65280", Text: "later-second"},
	}
	out1, st1 := Convert(comments, Options{})
	out2, st2 := Convert(comments, Options{})
	assert.Equal(t, out1, out2, "同输入必须逐字节一致")
	assert.Equal(t, st1, st2)

	lines := dialogueLines(t, out1)
	require.Len(t, lines, 3)
	assert.Contains(t, lines[0], "early", "事件按出现时间升序")
	assert.Contains(t, lines[1], "later-first", "同一时刻保持输入顺序")
	assert.Contains(t, lines[2], "later-second")
}

func TestStatsInvariant(t *testing.T) {
	comments := []Comment{
		{P: "bad"},
		{P: "1,1,255", Text: "ok"},
		{P: "1,1,255", Text: " "},
		{P: "2,5,0", Text: "顶"},
		{P: "x,y,z", Text: "?"},
	}
	_, st := Convert(comments, Options{})
	assert.Equal(t, st.Total, st.Converted+st.Skipped, "恒有 Total = Converted + Skipped")
	assert.GreaterOrEqual(t, st.Converted, st.Overlapped, "Overlapped 含于 Converted")
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ep01.ass")
	comments := []Comment{{CID: 1, P: "1,1,16777215", Text: "写盘"}}

	st, err := WriteFile(path, comments, Options{})
	require.NoError(t, err)
	assert.Equal(t, Stats{Total: 1, Converted: 1}, st)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	expect, _ := Convert(comments, Options{})
	assert.Equal(t, expect, string(data), "落盘内容与 Convert 输出一致")

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "目录里不残留临时文件")
	assert.Equal(t, "ep01.ass", entries[0].Name())
}

func TestWriteFileCreatesParentDirAndOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cache", "danmaku", "ep02.ass")

	_, err := WriteFile(path, []Comment{{CID: 1, P: "1,1,255", Text: "第一版"}}, Options{})
	require.NoError(t, err, "父目录不存在时自动创建")

	// 原子覆盖：第二次写同一路径直接替换，无残留临时文件。
	_, err = WriteFile(path, []Comment{{CID: 2, P: "2,1,255", Text: "第二版"}}, Options{})
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "第二版")
	assert.NotContains(t, string(data), "第一版")

	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	require.Len(t, entries, 1, "覆盖写后同样不残留临时文件")
}

func TestLayout(t *testing.T) {
	t.Run("空输入返回非 nil 空切片", func(t *testing.T) {
		for _, in := range [][]Comment{nil, {}} {
			events, st := Layout(in, Options{})
			require.NotNil(t, events, "空输入必须返回非 nil []Event{}，避免 JSON 序列化为 null")
			assert.Empty(t, events)
			assert.Equal(t, Stats{}, st)
		}
	})

	t.Run("滚动顶部底部与坏评论跳过", func(t *testing.T) {
		comments := []Comment{
			{CID: 1, P: "bad,1,255", Text: "跳过"},
			{CID: 2, P: "2.0,4,65280", Text: "底"},
			{CID: 3, P: "0.5,1,16777215", Text: "滚a"},
			{CID: 4, P: "1.0,5,16711680", Text: "顶"},
			{CID: 5, P: "1.0,2,255", Text: "未知模式"},
			{CID: 6, P: "3.0,1,255", Text: "   "},
		}
		events, st := Layout(comments, Options{})
		assert.Equal(t, Stats{Total: 6, Converted: 4, Skipped: 2, Overlapped: 0}, st)
		require.Len(t, events, 4)

		// 按出现时间升序：0.5(scroll) -> 1.0(top) -> 1.0(unknown->scroll) -> 2.0(bottom)
		assert.Equal(t, Event{
			Start: 0.5, End: 12.5, Mode: ModeScroll, Color: 0xFFFFFF,
			Text: "滚a", Width: 72, Y: 0, Overlapped: false,
		}, events[0])
		assert.Equal(t, Event{
			Start: 1.0, End: 6.0, Mode: ModeTop, Color: 0xFF0000,
			Text: "顶", Width: 48, Y: 0, Overlapped: false,
		}, events[1])
		// 0.5 时刻放的"滚a"(width=72) 在 1.0 时刻尚未完全释放，未知模式(width=192) 换到 1 号轨 (y=58)。
		assert.Equal(t, Event{
			Start: 1.0, End: 13.0, Mode: ModeScroll, Color: 0x0000FF,
			Text: "未知模式", Width: 192, Y: 58, Overlapped: false,
		}, events[2])
		assert.Equal(t, Event{
			Start: 2.0, End: 7.0, Mode: ModeBottom, Color: 0x00FF00,
			Text: "底", Width: 48, Y: 777, Overlapped: false,
		}, events[3])
	})

	t.Run("密集碰撞标记 Overlapped", func(t *testing.T) {
		// 默认几何：availableH=777, lineHeight=58 → 13 条轨道。
		// 同刻塞 15 条滚动 + 14 条顶部 → 分别有 2 条和 1 条强制重叠。
		comments := make([]Comment, 0, 29)
		for i := 0; i < 15; i++ {
			comments = append(comments, Comment{CID: int64(i + 1), P: "0,1,16777215", Text: "密"})
		}
		for i := 0; i < 14; i++ {
			comments = append(comments, Comment{CID: int64(100 + i), P: "0,5,16777215", Text: "顶"})
		}
		events, st := Layout(comments, Options{})
		assert.Equal(t, Stats{Total: 29, Converted: 29, Skipped: 0, Overlapped: 3}, st)
		require.Len(t, events, 29)

		overlappedCount := 0
		for i, ev := range events {
			if ev.Overlapped {
				overlappedCount++
			}
			// 滚动前 13 条不重叠、第 14~15 条重叠；顶部前 13 条不重叠、第 14 条重叠。
			wantOverlap := (i >= 13 && i < 15) || i == 28
			assert.Equal(t, wantOverlap, ev.Overlapped, "event[%d] overlapped mismatch", i)
		}
		assert.Equal(t, st.Overlapped, overlappedCount)
	})
}

func TestBuildRenderPayloadEmptyAndOverlappedJSON(t *testing.T) {
	emptyPayload, st := BuildRenderPayload(nil, Options{}, false)
	assert.Equal(t, Stats{}, st)
	assert.Equal(t, RenderPayloadVersion, emptyPayload.Version)
	assert.Equal(t, PlayResX, emptyPayload.PlayResX)
	assert.Equal(t, PlayResY, emptyPayload.PlayResY)
	assert.False(t, emptyPayload.Visible)
	assert.Equal(t, RenderStyle{
		FontName:       "PingFang SC",
		FontSize:       48,
		Opacity:        0.75,
		DisplayRatio:   0.72,
		ScrollDuration: 12,
		StillDuration:  5,
	}, emptyPayload.Style)
	require.NotNil(t, emptyPayload.Events)

	raw, err := json.Marshal(emptyPayload)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"events":[]`, "空事件列表必须序列化为 JSON 空数组而非 null")

	// FontSize=300 → 行高 360 → 2 条轨道，第 3 条同刻弹幕必须带 "overlapped":true，前两条省略该字段。
	dense, stDense := BuildRenderPayload([]Comment{
		{CID: 1, P: "0,5,16777215", Text: "一"},
		{CID: 2, P: "0,5,16777215", Text: "二"},
		{CID: 3, P: "0,5,16777215", Text: "三"},
	}, Options{FontSize: 300}, true)
	assert.Equal(t, Stats{Total: 3, Converted: 3, Overlapped: 1}, stDense)
	assert.True(t, dense.Visible)
	require.Len(t, dense.Events, 3)

	b0, err := json.Marshal(dense.Events[0])
	require.NoError(t, err)
	assert.NotContains(t, string(b0), "overlapped", "未重叠事件通过 omitempty 省略 overlapped")

	b2, err := json.Marshal(dense.Events[2])
	require.NoError(t, err)
	assert.Contains(t, string(b2), `"overlapped":true`)
}

func TestRenderPayloadGolden(t *testing.T) {
	payload, st := BuildRenderPayload(goldenComments(), Options{}, true)
	assert.Equal(t, Stats{Total: 16, Converted: 14, Skipped: 2}, st)

	raw, err := json.MarshalIndent(payload, "", "  ")
	require.NoError(t, err)
	got := string(raw) + "\n"

	goldenPath := filepath.Join("testdata", "golden_render_payload.json")
	if *updateGolden {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(goldenPath, []byte(got), 0o644))
		t.Log("已重新生成", goldenPath)
	}
	want, err := os.ReadFile(goldenPath)
	require.NoError(t, err, "黄金文件缺失时先用 -update 生成并人工检查")
	assert.Equal(t, string(want), got, "RenderPayload JSON 必须与黄金文件逐字节一致")
}
