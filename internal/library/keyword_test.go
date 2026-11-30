package library

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildMatchKeyword(t *testing.T) {
	s := func(n int) *int { return &n }

	cases := []struct {
		name   string
		title  string
		season *int
		want   string
	}{
		{"第一季只发标题", "Nama-Anaru", s(1), "Nama-Anaru"},
		{"无季号只发标题", "Nama-Anaru", nil, "Nama-Anaru"},
		{"第二季起补 Season N", "Kusuriya", s(3), "Kusuriya Season 3"},
		{"第二季补 Season 2", "Ao Ashi", s(2), "Ao Ashi Season 2"},
		{"标题已含中文第几季不重复补", "葬送的芙莉莲 第二季", s(2), "葬送的芙莉莲 第二季"},
		{"标题已含中文第三季不重复补", "無職轉生～到了異世界就拿出真本事～第三季", s(3), "無職轉生～到了異世界就拿出真本事～第三季"},
		{"标题已含英文序数季不重复补", "Re：Zero kara Hajimeru Isekai Seikatsu 4th Season", s(4), "Re：Zero kara Hajimeru Isekai Seikatsu 4th Season"},
		{"标题已含 Season N 不重复补", "Sono Bisque Doll wa Koi wo Suru Season 2", s(2), "Sono Bisque Doll wa Koi wo Suru Season 2"},
		{"标题已含罗马数字季不重复补", "Youjo Senki II", s(2), "Youjo Senki II"},
		{"标题已含日文片假名季不重复补", "某番 シーズン2", s(2), "某番 シーズン2"},
		{"空标题返回空串", "", s(2), ""},
		{"纯空白标题返回空串", "   ", s(3), ""},
		{"去除首尾空白后拼季号", "  Ao Ashi ", s(2), "Ao Ashi Season 2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, BuildMatchKeyword(tc.title, tc.season))
		})
	}
}
