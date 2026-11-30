// 匹配关键词构造 —— 移植自 animego matchKeyword.ts。
//
// 当 dandanplay 未索引文件指纹时，animego 后端只能靠 keyword 做兜底匹配
// （phase 1 宽松校验 → anime_cache 搜索 → dandanplay 搜索）。后端的 titlematch
// 只认 "Season 3" / "3rd Season" / "第三季" 等季措辞，并将其作为硬门槛，
// 而文件名里的 "S3" 在标题解析阶段会被剥掉；因此第 2 季起在这里显式补上 "Season N"。
package library

import (
	"fmt"
	"regexp"
	"strings"
)

// seasonWordingRE 与 animego matchKeyword.ts 的 SEASON_WORDING 一致：
// 标题本身已带后端可识别的季措辞时，不再重复拼 "Season N"。
var seasonWordingRE = regexp.MustCompile(
	`(?i)第[` + jsWS + `]*(?:[0-9]+|[一二三四五六七八九十]+)[` + jsWS + `]*[季期]|season[` + jsWS + `]*[0-9]+|[0-9]+(?:st|nd|rd|th)[` + jsWS + `]*season|シーズン[` + jsWS + `]*[0-9]+|\b(?:ii|iii|iv|vi|vii|viii|ix)\b`,
)

// BuildMatchKeyword 构造发给 /api/dandanplay/match 的关键词：
// 第 2 季起且标题未声明季号时补上 "Season N"；无标题时返回空串。
func BuildMatchKeyword(title string, season *int) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return ""
	}
	if season == nil || *season < 2 {
		return t
	}
	if seasonWordingRE.MatchString(t) {
		return t
	}
	return fmt.Sprintf("%s Season %d", t, *season)
}
