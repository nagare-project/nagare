package player

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/mpv"
	"github.com/nagare-project/nagare/internal/store"
)

// 播放器界面（mpv 里的 nagare 控制条，见 internal/mpv/ui）与播放管理器之间的消息。
//
// 界面 → nagare：ready（脚本加载好了，要一次状态）、anime4k <off|fast|hq>、danmaku <shown|hidden>、
// volume <0–130>、screenshot，以及切集用的 prev / next / upnext-now / upnext-cancel /
// upnext-retry / upnext-close（见 upnext.go）。
// nagare → 界面：uiState（起播、弹幕编排完、画质增强改了、邻居变了的时候各推一次）、屏幕提示
// （截图的结果、切集失败）、「下一集」卡片 upnext <json>（倒计时 / 正在准备 / 错误）与收起卡片 upnext-clear。

// uiVolumeMax 是界面能记下的最大音量（mpv 默认 volume-max）。
const uiVolumeMax = 130

// screenshotTitleMax 是截图文件名里标题部分的最多字符数（CJK 一个字 3 字节，60 个字也只有 180 字节）。
const screenshotTitleMax = 60

// uiState 是推给界面的状态，字段名与 ui/scripts/nagare/main.lua 的 apply_state 对应。
type uiState struct {
	Title   string `json:"title"`
	Info    string `json:"info"`
	Anime4K string `json:"anime4k"`
	// Nav 每次都带（没有邻居时是两个 false）：界面据此显示或藏起 ⏮ ⏭。
	Nav     uiNav      `json:"nav"`
	Danmaku *uiDanmaku `json:"danmaku,omitempty"`
}

// uiDanmakuEpisode 是弹幕选集列表里的单集条目。
type uiDanmakuEpisode struct {
	ID    int64  `json:"id"`
	Num   string `json:"num"`
	Title string `json:"title"`
}

// uiDanmakuSearchItem 是搜番结果列表里的单条候选作品。
type uiDanmakuSearchItem struct {
	Source        string `json:"source"`
	Title         string `json:"title"`
	DandanAnimeID int64  `json:"dandanAnimeId,omitempty"`
	BgmID         int    `json:"bgmId,omitempty"`
	Episodes      int    `json:"episodes,omitempty"`
}

// uiDanmaku 是弹幕浮层与进度条热力图的全部状态。
type uiDanmaku struct {
	HasTrack      bool                  `json:"hasTrack"`
	NativeRender  bool                  `json:"nativeRender,omitempty"`
	Visible       bool                  `json:"visible"`
	Loading       bool                  `json:"loading"`
	EpLabel       string                `json:"epLabel"`
	Count         int                   `json:"count"`
	AnimeTitle    string                `json:"animeTitle"`
	EpisodeID     int64                 `json:"episodeId"`
	Opacity       int                   `json:"opacity"`
	Area          float64               `json:"area"`
	FontSize      int                   `json:"fontSize"`
	ScrollDur     float64               `json:"scrollDur"`
	Heatmap       []float64             `json:"heatmap,omitempty"`
	Episodes      []uiDanmakuEpisode    `json:"episodes,omitempty"`
	AllLoaded     bool                  `json:"allLoaded"`
	LoadingAll    bool                  `json:"loadingAll"`
	Searching     bool                  `json:"searching"`
	SearchQuery   string                `json:"searchQuery"`
	SearchResults []uiDanmakuSearchItem `json:"searchResults,omitempty"`
	SearchError   string                `json:"searchError,omitempty"`
	NativePrompt  bool                  `json:"nativePrompt"`
}

// uiNav 是界面上的上一集 / 下一集按钮。
type uiNav struct {
	Prev      bool   `json:"prev"`
	Next      bool   `json:"next"`
	PrevLabel string `json:"prevLabel,omitempty"`
	NextLabel string `json:"nextLabel,omitempty"`
}

func navForUI(n Neighbors) uiNav {
	var out uiNav
	if n.Prev != nil {
		out.Prev, out.PrevLabel = true, n.Prev.Label
	}
	if n.Next != nil {
		out.Next, out.NextLabel = true, n.Next.Label
	}
	return out
}

// sourceLabel 是副标题里「从哪来的」那一段。
func sourceLabel(src MediaSource) string {
	if _, online := src.(*remoteSource); online {
		return "在线播放"
	}
	if isNetworkStream(src.MPVPath()) {
		return "磁力边下边播"
	}
	return "本地媒体库"
}

// buildUIState 拼出界面顶栏的标题与副标题：匹配到作品后用作品名，否则用文件名解析出的标题。
func buildUIState(sess *session, cfg store.PlayerConfig) uiState {
	binding := sess.bindingSnapshot()
	item := sess.item
	title := binding.Title
	if title == "" && item.ParsedTitle != nil {
		title = *item.ParsedTitle
	}
	if title == "" {
		title = item.FileName
	}
	episode := binding.Episode
	if episode <= 0 && item.Episode != nil {
		episode = *item.Episode
	}
	info := sourceLabel(sess.src)
	if episode > 0 {
		info = fmt.Sprintf("第 %d 集 · %s", episode, info)
	}
	preset := cfg.Anime4K
	if preset == mpv.Anime4KOff {
		preset = "off"
	}
	return uiState{Title: title, Info: info, Anime4K: preset, Nav: navForUI(sess.navSnapshot())}
}

// uiToast 让这个会话的界面弹一条屏幕提示。
func (m *Manager) uiToast(sess *session, text, sub string) {
	if sess == nil || sess.player == nil {
		return
	}
	if err := sess.player.SendUIToast(text, sub); err != nil {
		log.Printf("player: 推送屏幕提示失败：%v", err)
	}
}

// pushUIState 把当前状态推给这个会话的界面，返回推过去了没有。界面脚本还没加载好时 mpv 会拒绝这条
// （它加载好会发 ready 再要）。
func (m *Manager) pushUIState(sess *session) bool {
	if sess == nil || sess.player == nil {
		return false
	}
	if err := m.sendUIState(sess); err != nil {
		log.Printf("player: 推送播放器界面状态失败：%v", err)
		return false
	}
	return true
}

// uiStateFor 构造推送给界面脚本的完整状态（包含弹幕浮层与热力图数据）。
func (m *Manager) uiStateFor(sess *session) uiState {
	cfg := m.opts.Store.PlayerConfig()
	st := buildUIState(sess, cfg)
	st.Danmaku = m.buildUIDanmaku(sess, cfg)
	return st
}

// sendUIState 是 pushUIState 去掉日志的那一半：调用方自己决定失败要不要说（见 probeUI）。
// sess 与它的 player 必须非 nil。
func (m *Manager) sendUIState(sess *session) error {
	return sess.player.SendUIState(m.uiStateFor(sess))
}

// handleUIMessage 处理界面发来的一条消息。在会话的事件循环里同步调用（可以发 IPC 命令）。
func (m *Manager) handleUIMessage(sess *session, args []string) {
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "ready":
		m.pushUIState(sess)
	case "anime4k":
		if len(args) < 2 {
			return
		}
		preset := args[1]
		if preset == "off" {
			preset = mpv.Anime4KOff
		}
		if !mpv.ValidAnime4K(preset) {
			return
		}
		// 界面已经先报了「画质增强：…」；失败时要用失败提示盖掉它，并把真实的档位推回去
		if _, err := m.opts.Store.UpdatePlayerConfig(func(c *store.PlayerConfig) { c.Anime4K = preset }); err != nil {
			log.Printf("player: 保存画质增强设置失败：%v", err)
			m.uiToast(sess, "画质增强没能保存", "设置还是原来的档位")
			m.pushUIState(sess)
			return
		}
		if sess != nil && sess.player != nil {
			if err := sess.player.SetShaders(m.shaders()); err != nil {
				log.Printf("player: 画质增强没能套到正在播放的窗口上：%v", err)
				m.uiToast(sess, "画质增强没能套到这个窗口上", "设置已保存，下次开始播放时生效")
			}
		}
		m.pushUIState(sess)
	case "screenshot":
		m.takeScreenshot(sess)
	case "danmaku":
		if len(args) < 2 {
			return
		}
		hidden := args[1] == "hidden"
		if m.opts.Store != nil {
			if _, err := m.opts.Store.UpdatePlayerConfig(func(c *store.PlayerConfig) { c.DanmakuHidden = hidden }); err != nil {
				log.Printf("player: 保存弹幕开关失败：%v", err)
			}
		}
		if m.nativeDanmaku() {
			m.setNativeDanmakuVisible(sess, !hidden)
			m.pushUIState(sess)
		}
	case "danmaku-style":
		m.handleDanmakuStyle(sess, args)
	case "danmaku-reset":
		m.handleDanmakuReset(sess)
	case "danmaku-source":
		m.handleDanmakuSource(sess, args)
	case "danmaku-load-all":
		m.handleDanmakuLoadAll(sess)
	case "danmaku-search":
		m.handleDanmakuSearch(sess, args)
	case "danmaku-search-prompt":
		m.handleDanmakuSearchPrompt(sess)
	case "danmaku-pick-anime":
		m.handleDanmakuPickAnime(sess, args)
	case "volume":
		if len(args) < 2 {
			return
		}
		v, err := strconv.Atoi(args[1])
		if err != nil {
			return
		}
		v = max(0, min(uiVolumeMax, v))
		if _, err := m.opts.Store.UpdatePlayerConfig(func(c *store.PlayerConfig) { c.Volume = &v }); err != nil {
			log.Printf("player: 保存音量失败：%v", err)
		}
	}
}

// uiLaunchOptions 是起播时与界面有关的参数：配置目录、上次的音量。
// 界面配置准备失败不阻断播放：mpv 退回它自带的控制条，但带 --no-config —— 不能因此去读用户
// 自己的配置，那会把自动接下一集、自己续播的冲突带回来。
func (m *Manager) uiLaunchOptions() (configDir string, noConfig bool, volume *int) {
	if m.opts.UIConfigDir != nil {
		dir, err := m.opts.UIConfigDir()
		if err != nil {
			log.Printf("player: 播放器界面没准备好（这次用 mpv 自带的控制条）：%v", err)
			noConfig = true
		} else {
			configDir = dir
		}
	}
	return configDir, noConfig, m.opts.Store.PlayerConfig().Volume
}

// screenshotName 是截图的文件名：作品名 + 播放位置 + 截下的时刻（带到毫秒，连按也不会互相覆盖）。
func screenshotName(title string, pos float64, now time.Time) string {
	clean := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`\/:*?"<>|`, r) || r < 0x20 {
			return '_'
		}
		return r
	}, strings.TrimSpace(title))
	if clean == "" {
		clean = "nagare"
	}
	// 文件名上限 255 字节：标题退回到很长的原文件名时截短（按字符截，不切坏 UTF-8）
	if r := []rune(clean); len(r) > screenshotTitleMax {
		clean = string(r[:screenshotTitleMax])
	}
	t := max(0, int(pos))
	// JPG 而不是 PNG：mpv 截图时整个主循环停着，1080p 的 PNG 要编 3 秒（画面冻 3 秒、10MB），
	// JPG（mpv 默认的 90 质量）0.1–0.4 秒、约 400KB
	return fmt.Sprintf("%s %02d-%02d-%02d %s.jpg", clean, t/3600, t%3600/60, t%60, now.Format("20060102-150405.000"))
}

// takeScreenshot 截一张带字幕与弹幕的图放进截图目录，结果作为屏幕提示推回界面。
func (m *Manager) takeScreenshot(sess *session) {
	if sess == nil || sess.player == nil {
		return
	}
	dir := m.opts.ScreenshotDir
	toast := func(text, sub string) { m.uiToast(sess, text, sub) }
	if dir == "" {
		if _, err := sess.player.Command("screenshot", "subtitles"); err != nil {
			toast("截图失败", err.Error())
			return
		}
		toast("已截图", "")
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		toast("截图失败", "建不了截图目录："+dir)
		return
	}
	path := filepath.Join(dir, screenshotName(buildUIState(sess, store.PlayerConfig{}).Title, sess.player.State().TimePos, time.Now()))
	if _, err := sess.player.Command("screenshot-to-file", path, "subtitles"); err != nil {
		toast("截图失败", err.Error())
		return
	}
	toast("已截图", dir)
}

// uiScriptOpts 是交给界面脚本的设置。thumbfast 要另起一个 mpv 生成缩略图：它默认找 PATH 里的
// mpv，而 Windows 包与 Nagare.app 里的 mpv 是内置的、不在 PATH 里，所以把命令行 mpv 的绝对路径给它
// （桌面窗口里播放用的是进程内 libmpv，这里给的是另外探测到的命令行 mpv，见 Manager.thumbnailMPV）。
func uiScriptOpts(configDir, mpvPath string) []string {
	if configDir == "" || mpvPath == "" {
		return nil
	}
	return []string{"thumbfast-mpv_path=" + mpvPath}
}
