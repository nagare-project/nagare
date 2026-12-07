package store

// PlayerConfig 是播放器（mpv）相关的用户设置。
type PlayerConfig struct {
	// Anime4K 是实时超分预设：空串关（默认）、"fast" 标准、"hq" 高质量（见 mpv.Anime4KShaders）。
	Anime4K string `json:"anime4k,omitempty"`
	// Volume 是播放器界面里最后调到的音量（0–130）；nil = 从没调过，用 mpv 默认。
	Volume *int `json:"volume,omitempty"`
	// DanmakuHidden：用户在播放器里关掉了弹幕，下一集起播时也保持关着。
	DanmakuHidden bool `json:"danmakuHidden,omitempty"`
}

func (c PlayerConfig) clone() PlayerConfig {
	if c.Volume != nil {
		v := *c.Volume
		c.Volume = &v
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
