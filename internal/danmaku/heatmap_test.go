package danmaku

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHeatmapInvalidBuckets(t *testing.T) {
	comments := []Comment{{CID: 1, P: "10,1,16777215", Text: "hi"}}
	assert.Nil(t, Heatmap(comments, 100, 0))
	assert.Nil(t, Heatmap(comments, 100, -5))
	assert.Nil(t, Heatmap(nil, 0, 0))
}

func TestHeatmapEmptyAndInvalidComments(t *testing.T) {
	assert.Equal(t, []float64{0, 0, 0, 0}, Heatmap(nil, 100, 4))
	assert.Equal(t, []float64{0, 0, 0, 0}, Heatmap([]Comment{}, 100, 4))

	bad := []Comment{
		{CID: 1, P: "bad"},
		{CID: 2, P: "-1.5,1,16777215", Text: "negative"},
		{CID: 3, P: "NaN,1,16777215", Text: "nan"},
		{CID: 4, P: "10,1,16777215", Text: "   "},       // 空正文
		{CID: 5, P: "10,1,99999999", Text: "bad-color"}, // 越界颜色
		{CID: 6, P: "120,1,16777215", Text: "past-end"}, // 超出 durationSec
	}
	assert.Equal(t, []float64{0, 0, 0, 0}, Heatmap(bad, 100, 4))
}

func TestHeatmapBoundaryTimestamps(t *testing.T) {
	// durationSec = 100, buckets = 4 → 桶区间 [0,25), [25,50), [50,75), [75,100]
	comments := []Comment{
		{CID: 1, P: "0,1,16777215", Text: "start"},          // 桶 0
		{CID: 2, P: "24.999,1,16777215", Text: "end-b0"},    // 桶 0
		{CID: 3, P: "25,1,16777215", Text: "start-b1"},      // 桶 1
		{CID: 4, P: "100,1,16777215", Text: "exact-end"},    // 夹紧到最后一桶（桶 3）
		{CID: 5, P: "100.001,1,16777215", Text: "overflow"}, // 超出 durationSec 忽略
	}
	// 桶计数：[2, 1, 0, 1] → 归一化 [1, 0.5, 0, 0.5]
	got := Heatmap(comments, 100, 4)
	assert.Equal(t, []float64{1, 0.5, 0, 0.5}, got)
}

func TestHeatmapFallbackWhenDurationNonPositiveOrNonFinite(t *testing.T) {
	comments := []Comment{
		{CID: 1, P: "0,1,16777215", Text: "a"},
		{CID: 2, P: "5,1,16777215", Text: "b"},
		{CID: 3, P: "10,1,16777215", Text: "c"},
		{CID: 4, P: "10,1,16777215", Text: "d"},
	}
	// span 回落为 maxStart=10，buckets=4：0→桶0(1), 5→桶2(1), 10→桶3(2) → [0.5, 0, 0.5, 1]
	want := []float64{0.5, 0, 0.5, 1}
	assert.Equal(t, want, Heatmap(comments, 0, 4))
	assert.Equal(t, want, Heatmap(comments, -10, 4))
	assert.Equal(t, want, Heatmap(comments, math.NaN(), 4))
	assert.Equal(t, want, Heatmap(comments, math.Inf(1), 4))

	// 所有有效评论都在 t=0 且 durationSec<=0：全部落入桶 0
	allZero := []Comment{
		{CID: 1, P: "0,1,16777215", Text: "a"},
		{CID: 2, P: "0,5,16777215", Text: "b"},
	}
	assert.Equal(t, []float64{1, 0, 0, 0}, Heatmap(allZero, 0, 4))
}

func TestHeatmapUniformAndPeakedRoundingAndDeterminism(t *testing.T) {
	// 均匀分布：每桶 2 条 → 全为 1
	uniform := []Comment{
		{CID: 1, P: "1,1,16777215", Text: "a"},
		{CID: 2, P: "2,1,16777215", Text: "b"},
		{CID: 3, P: "30,1,16777215", Text: "c"},
		{CID: 4, P: "40,1,16777215", Text: "d"},
		{CID: 5, P: "60,1,16777215", Text: "e"},
		{CID: 6, P: "70,1,16777215", Text: "f"},
		{CID: 7, P: "80,1,16777215", Text: "g"},
		{CID: 8, P: "90,1,16777215", Text: "h"},
	}
	assert.Equal(t, []float64{1, 1, 1, 1}, Heatmap(uniform, 100, 4))

	// 尖峰分布验证 3 位小数四舍五入：桶计数 [1, 3, 2, 0] → [0.333, 1, 0.667, 0]
	peaked := []Comment{
		{CID: 1, P: "5,1,16777215", Text: "a"},
		{CID: 2, P: "30,1,16777215", Text: "b"},
		{CID: 3, P: "35,1,16777215", Text: "c"},
		{CID: 4, P: "40,1,16777215", Text: "d"},
		{CID: 5, P: "55,1,16777215", Text: "e"},
		{CID: 6, P: "60,1,16777215", Text: "f"},
	}
	got1 := Heatmap(peaked, 100, 4)
	got2 := Heatmap(peaked, 100, 4)
	assert.Equal(t, []float64{0.333, 1, 0.667, 0}, got1)
	assert.Equal(t, got1, got2, "同输入结果必须完全确定")

	// 单桶边界
	one := Heatmap(peaked, 100, 1)
	require.Len(t, one, 1)
	assert.Equal(t, 1.0, one[0])
}
