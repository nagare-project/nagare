package danmaku

import "math"

const heatmapRoundScale = 1000

// Heatmap 把弹幕按出现时间均匀分桶并归一化到 [0, 1]，供播放器进度条上方绘制高能热力波形。
//
// 纯函数、确定性输出：
//   - buckets <= 0 返回 nil；
//   - 坏评论（与 Convert 共用 parseComment 校验）忽略；无有效评论时返回长度为 buckets 的全零切片；
//   - durationSec > 0（且有限）时以 durationSec 为时间跨度，超出 durationSec 的评论忽略，
//     start == durationSec 归入最后一个桶；
//   - durationSec <= 0（或非有限数）时回落到有效评论的最大出现时间；若最大时间仍为 0，全部落入第 0 桶；
//   - 各桶计数除以最大桶计数，结果四舍五入保留 3 位小数，便于紧凑 JSON 传输与确定性断言。
func Heatmap(comments []Comment, durationSec float64, buckets int) []float64 {
	if buckets <= 0 {
		return nil
	}

	hasDuration := durationSec > 0 && !math.IsNaN(durationSec) && !math.IsInf(durationSec, 0)

	starts := make([]float64, 0, len(comments))
	maxStart := 0.0
	for _, c := range comments {
		it, ok := parseComment(c)
		if !ok {
			continue
		}
		if hasDuration && it.start > durationSec {
			continue
		}
		starts = append(starts, it.start)
		if it.start > maxStart {
			maxStart = it.start
		}
	}

	out := make([]float64, buckets)
	if len(starts) == 0 {
		return out
	}

	span := durationSec
	if !hasDuration {
		span = maxStart
	}

	counts := make([]int, buckets)
	maxCount := 0
	for _, start := range starts {
		idx := 0
		if span > 0 {
			idx = min(buckets-1, int(start/span*float64(buckets)))
			if idx < 0 {
				idx = 0
			}
		}
		counts[idx]++
		if counts[idx] > maxCount {
			maxCount = counts[idx]
		}
	}

	if maxCount == 0 {
		return out
	}
	invMax := 1.0 / float64(maxCount)
	for i, cnt := range counts {
		if cnt == 0 {
			continue
		}
		out[i] = math.Round(float64(cnt)*invMax*heatmapRoundScale) / heatmapRoundScale
	}
	return out
}
