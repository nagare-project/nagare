package desktop

import "context"

// DanmakuSpotlightAnime 是 Spotlight 列表里展示的候选番剧。
type DanmakuSpotlightAnime struct {
	Title         string `json:"title"`
	DandanAnimeID int64  `json:"dandanAnimeId"`
	BgmID         int    `json:"bgmId"`
	Episodes      int    `json:"episodes"`
}

// DanmakuSpotlightEpisode 是 Spotlight 选集网格里的单集项。
type DanmakuSpotlightEpisode struct {
	ID    int64  `json:"id"`
	Num   string `json:"num"`
	Title string `json:"title"`
}

// DanmakuSpotlightRequest 描述一次弹幕 Spotlight 选番会话的初值与异步数据回调。
type DanmakuSpotlightRequest struct {
	InitialQuery     string
	InitialResults   []DanmakuSpotlightAnime
	CurrentEpisodeID int64
	Search           func(ctx context.Context, keyword string) ([]DanmakuSpotlightAnime, error)
	Episodes         func(ctx context.Context, anime DanmakuSpotlightAnime) ([]DanmakuSpotlightEpisode, error)
}

// DanmakuSpotlightPick 是用户在 Spotlight 中选中的最终结果。
type DanmakuSpotlightPick struct {
	Anime     DanmakuSpotlightAnime
	Episodes  []DanmakuSpotlightEpisode
	EpisodeID int64
}
