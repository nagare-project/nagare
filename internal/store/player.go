package store

// DanmakuConfig 是播放器内弹幕渲染与排版的覆盖参数。
// 每个字段都是指针：nil 表示沿用默认值，只持久化用户调整过的项。
type DanmakuConfig struct {
	Opacity      *int     `json:"opacity,omitempty"`      // 10..100, nil=default (75)
	DisplayRatio *float64 `json:"displayRatio,omitempty"` // 0.25..1.0, nil=default (0.75)
	FontSize     *int     `json:"fontSize,omitempty"`     // 1..100 scale (mapped to 10..50px on 1080p canvas), nil=default (50)
	ScrollDur    *float64 `json:"scrollDur,omitempty"`    // scroll duration in seconds, nil=default (11)
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (d DanmakuConfig) clone() DanmakuConfig {
	return DanmakuConfig{
		Opacity:      clonePtr(d.Opacity),
		DisplayRatio: clonePtr(d.DisplayRatio),
		FontSize:     clonePtr(d.FontSize),
		ScrollDur:    clonePtr(d.ScrollDur),
	}
}

// PlayerConfig 是播放器（mpv）相关的用户设置。
type PlayerConfig struct {
	// Anime4K 是实时超分预设：空串关（默认）、"fast" 标准、"hq" 高质量（见 mpv.Anime4KShaders）。
	Anime4K string `json:"anime4k,omitempty"`
	// Volume 是播放器界面里最后调到的音量（0–130）；nil = 从没调过，用 mpv 默认。
	Volume *int `json:"volume,omitempty"`
	// DanmakuHidden：用户在播放器里关掉了弹幕，下一集起播时也保持关着。
	DanmakuHidden bool `json:"danmakuHidden,omitempty"`
	// Danmaku 是弹幕视觉参数覆盖；nil = 全部沿用默认值。
	Danmaku *DanmakuConfig `json:"danmaku,omitempty"`
}

func (c PlayerConfig) clone() PlayerConfig {
	c.Volume = clonePtr(c.Volume)
	if c.Danmaku != nil {
		d := c.Danmaku.clone()
		c.Danmaku = &d
	}
	return c
}

// PlayerConfig 读取播放器设置；从未设置过时是零值（全关）。
func (s *Store) PlayerConfig() PlayerConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data.Player == nil {
		return PlayerConfig{}
	}
	return s.data.Player.clone()
}

// UpdatePlayerConfig 在写锁内读改写播放器设置。
func (s *Store) UpdatePlayerConfig(mutate func(c *PlayerConfig)) (PlayerConfig, error) {
	var out PlayerConfig
	err := s.write(func(d *Data) (bool, error) {
		var c PlayerConfig
		if d.Player != nil {
			c = d.Player.clone()
		}
		mutate(&c)
		stored := c.clone()
		d.Player = &stored
		out = c.clone()
		return true, nil
	})
	if err != nil {
		return PlayerConfig{}, err
	}
	return out, nil
}
