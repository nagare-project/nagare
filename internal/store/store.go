// Package store 是 nagare 的本地持久化：单 JSON 文件 + 内存态，写入走原子替换。
// M1 的量级（千集）JSON 绰绰有余，真到瓶颈再换引擎。
// 文件里含 animego 会话凭证，权限必须 0600 —— 与 config 同一条安全要求。
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nagare-project/nagare/internal/random"
)

// Folder 是用户添加的媒体库根目录。
type Folder struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	AddedAt int64  `json:"addedAt"`
}

// Binding 是某个文件（软 id）与 dandanplay/animego 的匹配结果。
type Binding struct {
	AnilistID       int    `json:"anilistId,omitempty"`
	DandanAnimeID   int64  `json:"dandanAnimeId,omitempty"`
	BgmID           int    `json:"bgmId,omitempty"`
	DandanEpisodeID int64  `json:"dandanEpisodeId,omitempty"`
	Episode         int    `json:"episode,omitempty"`
	Title           string `json:"title,omitempty"`
	EpisodeTitle    string `json:"episodeTitle,omitempty"`
	// CoverURL 是番剧封面（animego 匹配接口本来就返回，M1 时丢掉了）。
	// 存下来的意义：匹配只在首次播放前发生，把它落盘之后，媒体库界面
	// 对【播过的】作品就有图可用，不必为了显示封面再发一轮请求 ——
	// animego 全局限速 1 req/s，为一屏封面打一轮请求是不可接受的。
	CoverURL  string `json:"coverUrl,omitempty"`
	MatchedAt int64  `json:"matchedAt"`
}

// Progress 是单文件的观看进度（挂软 id；文件改名后 id 变化即视为新条目，M1 接受）。
type Progress struct {
	PositionSec float64 `json:"positionSec"`
	DurationSec float64 `json:"durationSec"`
	UpdatedAt   int64   `json:"updatedAt"`
	Completed   bool    `json:"completed"`
	// Synced：完成标记是否已回写 animego（避免每次退出重复调接口）。
	Synced bool `json:"synced"`
	// SyncedEpisode 是实际写进账号的作品集号。跨季连续编号的文件会换算（文件里 38 → 第 10 集），
	// 改关联时列「写到了别的作品上的集」要用这个，而不是文件里的集号。0 = 没记（旧数据）。
	SyncedEpisode int `json:"syncedEpisode,omitempty"`
	// SyncHold 记下这一集按哪条匹配回写时被规则挡下了（集号换算不出来、服务端拒收这一集），
	// 再试多半也是同样的结果。启动时的补发在一段时间内跳过它，免得每次启动都弹同一条横幅；
	// 匹配变了（改了关联、重新认出作品）就不再算挡下，重看这一集看完时也照常再试。零值 = 没有被挡下。
	SyncHold SyncHold `json:"syncHold,omitzero"`
}

// SyncHold 是一次被规则挡下的回写所用的匹配（作品 + 文件里的集号）与挡下的时间。
type SyncHold struct {
	AnilistID int `json:"anilistId"`
	Episode   int `json:"episode"`
	// At 是挡下的时间（毫秒）：过一阵补发会再试一次（总集数、集号偏移可能已经补上了）。
	At int64 `json:"at"`
}

// Holds：按这条匹配（anilistID 的文件里第 episode 集）回写是不是已经被挡下过。
func (h SyncHold) Holds(anilistID, episode int) bool {
	return h.AnilistID > 0 && h.AnilistID == anilistID && h.Episode == episode
}

// AnimegoSession 是 animego 账号会话（access 15 分钟 + refresh cookie 7 天）。
type AnimegoSession struct {
	Email         string `json:"email,omitempty"`
	AccessToken   string `json:"accessToken,omitempty"`
	RefreshCookie string `json:"refreshCookie,omitempty"`
}

// RulesConfig 是磁力源规则的用户配置：规则从哪来、哪些源被禁用（决议 A3：本体零内置源）。
type RulesConfig struct {
	RemoteURL  string   `json:"remoteUrl,omitempty"`
	LocalDir   string   `json:"localDir,omitempty"`
	Disabled   []string `json:"disabled,omitempty"`
	LastSyncAt int64    `json:"lastSyncAt,omitempty"`
}

func (c RulesConfig) clone() RulesConfig {
	c.Disabled = cloneSlice(c.Disabled)
	return c
}

// SourcePluginConfig 是用户显式安装的本地来源插件配置。本体只保存用户选择的
// 绝对路径，不附带可执行文件、来源规则或默认地址。
type SourcePluginConfig struct {
	Enabled    bool   `json:"enabled"`
	Executable string `json:"executable,omitempty"`
	Root       string `json:"root,omitempty"`
}

// SchemaVersion 是状态文件的格式版本。旧文件没有这个字段（按 1 算）；
// 第一次以不同版本打开时先备份一份再改写（见 backupBeforeUpgrade）。
//
// 2：加入 Associations（作品分组的手动关联）。
const SchemaVersion = 2

// Data 是落盘的全部状态。
type Data struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Folders       []Folder            `json:"folders"`
	Hashes        map[string]string   `json:"hashes"`   // fileID → 16MB MD5（懒算缓存）
	Bindings      map[string]Binding  `json:"bindings"` // fileID → 匹配
	Progress      map[string]Progress `json:"progress"` // fileID → 进度
	Animego       AnimegoSession      `json:"animego"`
	Rules         RulesConfig         `json:"rules"`
	SourcePlugin  SourcePluginConfig  `json:"sourcePlugin"`
	// Torrent 存指针：nil = 从未配置过，读取时回落到 DefaultTorrentConfig。
	Torrent *TorrentConfig `json:"torrent,omitempty"`
	// Associations：clusterKey → 用户手动认定的目录作品（见 associations.go）。
	Associations map[string]Association `json:"associations"`
	// IdentifyAttempts：fileID → 媒体库自动识别上一次拿它去问、得到确定答复的时间（见 identify.go）。
	IdentifyAttempts map[string]int64 `json:"identifyAttempts,omitempty"`
	// IdentifyGeneration 是 IdentifyAttempts 对应的识别算法代数（纯缓存，不进 SchemaVersion）。
	// 识别算法升级并递增代数时，自动清一次旧冷却记录，让此前未命中的文件立刻重试。
	IdentifyGeneration int `json:"identifyGeneration,omitempty"`
	// Downloads：infohash → 磁力下载任务（见 downloads.go）。
	Downloads map[string]Download `json:"downloads,omitempty"`
	// Player 是播放器设置（见 player.go）；nil = 从未设置过。
	Player *PlayerConfig `json:"player,omitempty"`
}

func emptyData() Data {
	return Data{
		SchemaVersion: SchemaVersion,
		Folders:       []Folder{},
		Hashes:        map[string]string{},
		Bindings:      map[string]Binding{},
		Progress:      map[string]Progress{},
		Associations:  map[string]Association{},
	}
}

// Store 是并发安全的状态容器；每次变更走 Copy-on-Write 原子落盘，
// 写盘期间不持有读锁，读操作始终看到已落盘提交的一致视图。
type Store struct {
	path    string
	writeMu sync.Mutex
	mu      sync.RWMutex
	data    Data
	// saveFn 为空时走 saveToDisk；测试可注入以控制落盘时机或模拟失败。
	saveFn func(Data) error
}

// Open 读取（或初始化）状态文件。解析失败是硬错误 —— 绝不静默重建用户状态。
func Open(path string) (*Store, error) {
	s := &Store{path: path, data: emptyData()}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取状态文件 %s: %w", path, err)
	}
	// 版本号以文件里写的为准：旧文件没有这个字段，不能沿用 emptyData 预填的当前版本。
	s.data.SchemaVersion = 0
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("解析状态文件 %s（如需放弃旧状态请手动删除该文件）: %w", path, err)
	}
	// 老文件缺 map 字段时补齐，避免 nil map 写入 panic。
	if s.data.Hashes == nil {
		s.data.Hashes = map[string]string{}
	}
	if s.data.Bindings == nil {
		s.data.Bindings = map[string]Binding{}
	}
	if s.data.Progress == nil {
		s.data.Progress = map[string]Progress{}
	}
	if s.data.Folders == nil {
		s.data.Folders = []Folder{}
	}
	if s.data.Associations == nil {
		s.data.Associations = map[string]Association{}
	}
	// 版本不同就先备份：升级时留住旧格式；从更新的版本降级回来时，下一次写入会丢掉
	// 这个版本不认识的字段，同样要留一份。
	if s.data.SchemaVersion != SchemaVersion {
		from := max(s.data.SchemaVersion, 1)
		if err := backupBeforeUpgrade(path, raw, from); err != nil {
			return nil, err
		}
		s.data.SchemaVersion = SchemaVersion
	}
	return s, nil
}

// write 串行化一次状态变更：在 writeMu 下深拷贝当前状态并执行 mutate，
// 在不持有 mu 的情况下落盘，落盘成功后才短持 mu.Lock 原子切换内存视图。
// 若 mutate 返回 changed=false 或落盘失败，在线 s.data 不会被修改。
func (s *Store) write(mutate func(d *Data) (changed bool, err error)) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.RLock()
	next := cloneData(s.data)
	s.mu.RUnlock()

	changed, err := mutate(&next)
	if err != nil || !changed {
		return err
	}
	if err := s.persist(next); err != nil {
		return err
	}

	s.mu.Lock()
	s.data = next
	s.mu.Unlock()
	return nil
}

func (s *Store) persist(data Data) error {
	if s.saveFn != nil {
		return s.saveFn(data)
	}
	return s.saveToDisk(data)
}

// saveToDisk 原子落盘（tmp + rename，0600/0700）。调用方必须已持 writeMu。
func (s *Store) saveToDisk(data Data) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建状态目录: %w", err)
	}
	// MkdirAll 只对新建目录生效 0700；state.json 含会话凭证，已存在的宽权限
	// 目录也要收紧（与 config.Save 同款处理，不依赖调用顺序）。
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("收紧状态目录权限: %w", err)
	}
	buf, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化状态: %w", err)
	}
	// 写临时文件 → fsync → 原子改名：断电/崩溃时要么是旧内容要么是新内容，
	// 不会留下半截 JSON（解析失败是硬错误，半截文件会让下次启动直接失败）。
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("创建临时状态 %s: %w", tmp, err)
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("写入临时状态 %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("刷盘临时状态 %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("关闭临时状态 %s: %w", tmp, err)
	}
	// O_CREATE 的权限受 umask 影响，显式收紧（文件含会话凭证）。
	if err := os.Chmod(tmp, 0o600); err != nil {
		return fmt.Errorf("收紧状态权限: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return fmt.Errorf("替换状态文件: %w", err)
	}
	return nil
}

// Snapshot 返回当前状态的深拷贝（读方随意持有，不与内部共享）。
func (s *Store) Snapshot() Data {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneData(s.data)
}

// AddFolder 添加媒体库目录；重复路径报错。
func (s *Store) AddFolder(path string) (Folder, error) {
	var created Folder
	err := s.write(func(d *Data) (bool, error) {
		for _, f := range d.Folders {
			if f.Path == path {
				return false, fmt.Errorf("目录已在库中：%s", path)
			}
		}
		created = Folder{ID: "f-" + random.Hex(4), Path: path, AddedAt: time.Now().UnixMilli()}
		d.Folders = append(d.Folders, created)
		return true, nil
	})
	if err != nil {
		return Folder{}, err
	}
	return created, nil
}

// RemoveFolder 按 id 移除目录；返回是否存在。
func (s *Store) RemoveFolder(id string) (bool, error) {
	found := false
	err := s.write(func(d *Data) (bool, error) {
		kept := make([]Folder, 0, len(d.Folders))
		for _, f := range d.Folders {
			if f.ID == id {
				found = true
				continue
			}
			kept = append(kept, f)
		}
		if !found {
			return false, nil
		}
		d.Folders = kept
		return true, nil
	})
	return found, err
}

// SetHash 缓存懒算出的 16MB hash。
func (s *Store) SetHash(fileID, hash string) error {
	return s.write(func(d *Data) (bool, error) {
		if d.Hashes == nil {
			d.Hashes = map[string]string{}
		}
		d.Hashes[fileID] = hash
		return true, nil
	})
}

// Hash 读取缓存的 hash；无则空串。
func (s *Store) Hash(fileID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Hashes[fileID]
}

// SetBinding 保存匹配结果。
func (s *Store) SetBinding(fileID string, b Binding) error {
	return s.write(func(d *Data) (bool, error) {
		if d.Bindings == nil {
			d.Bindings = map[string]Binding{}
		}
		d.Bindings[fileID] = b
		return true, nil
	})
}

// UpdateBinding 在写锁内原子读改写单个文件的绑定记录；mutate 返回 false 时跳过落盘。
func (s *Store) UpdateBinding(fileID string, mutate func(b *Binding, exists bool) bool) (Binding, error) {
	var out Binding
	err := s.write(func(d *Data) (bool, error) {
		if d.Bindings == nil {
			d.Bindings = map[string]Binding{}
		}
		cur, exists := d.Bindings[fileID]
		if !mutate(&cur, exists) {
			out = cur
			return false, nil
		}
		d.Bindings[fileID] = cur
		out = cur
		return true, nil
	})
	return out, err
}

// Binding 读取匹配结果。
func (s *Store) Binding(fileID string) (Binding, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.data.Bindings[fileID]
	return b, ok
}

// CoverURLs 列出媒体库用得到的封面原始地址（去重）：匹配结果里的封面与手动认定的作品封面。
// 封面缓存淘汰时把它们排到最后（离线时媒体库还要显示）。只拷出地址，不像 Snapshot 那样复制整份状态。
func (s *Store) CoverURLs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]bool, len(s.data.Bindings))
	out := make([]string, 0, len(s.data.Bindings))
	add := func(u string) {
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	for _, b := range s.data.Bindings {
		add(b.CoverURL)
	}
	for _, a := range s.data.Associations {
		if a.Mode == AssociationManual {
			add(a.CoverURL)
		}
	}
	return out
}

// SetProgress 保存进度。
func (s *Store) SetProgress(fileID string, p Progress) error {
	return s.write(func(d *Data) (bool, error) {
		if d.Progress == nil {
			d.Progress = map[string]Progress{}
		}
		d.Progress[fileID] = p
		return true, nil
	})
}

// UpdateProgress 在写锁内原子读改写单个文件的观看进度；mutate 返回 false 时跳过落盘。
func (s *Store) UpdateProgress(fileID string, mutate func(p *Progress, exists bool) bool) (Progress, error) {
	var out Progress
	err := s.write(func(d *Data) (bool, error) {
		if d.Progress == nil {
			d.Progress = map[string]Progress{}
		}
		cur, exists := d.Progress[fileID]
		if !mutate(&cur, exists) {
			out = cur
			return false, nil
		}
		d.Progress[fileID] = cur
		out = cur
		return true, nil
	})
	return out, err
}

// Progress 读取进度。
func (s *Store) Progress(fileID string) (Progress, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.data.Progress[fileID]
	return p, ok
}

// SetAnimegoSession 保存 animego 会话（登录/刷新后调用）。
func (s *Store) SetAnimegoSession(sess AnimegoSession) error {
	return s.write(func(d *Data) (bool, error) {
		d.Animego = sess
		return true, nil
	})
}

// AnimegoSession 读取会话。
func (s *Store) AnimegoSession() AnimegoSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Animego
}

// RulesConfig 读取磁力源规则配置（Disabled 是副本）。
func (s *Store) RulesConfig() RulesConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.Rules.clone()
}

// SetRulesConfig 保存磁力源规则配置。
func (s *Store) SetRulesConfig(c RulesConfig) error {
	return s.write(func(d *Data) (bool, error) {
		d.Rules = c.clone()
		return true, nil
	})
}

// UpdateRulesConfig 在锁内读改写规则配置：并发的两个变更不会互相盖掉对方的改动
// （分开 Get/Set 是经典的丢失更新）。
func (s *Store) UpdateRulesConfig(mutate func(c *RulesConfig)) error {
	return s.write(func(d *Data) (bool, error) {
		c := d.Rules.clone()
		mutate(&c)
		d.Rules = c.clone()
		return true, nil
	})
}

// SourcePluginConfig 读取本地来源插件配置。
func (s *Store) SourcePluginConfig() SourcePluginConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data.SourcePlugin
}

// SetSourcePluginConfig 保存本地来源插件配置。
func (s *Store) SetSourcePluginConfig(config SourcePluginConfig) error {
	return s.write(func(d *Data) (bool, error) {
		d.SourcePlugin = config
		return true, nil
	})
}

// defaultListenPort 是 BT 监听端口的默认值：避开常见 BT 端口段（6881-6889）
// 以减少运营商针对性限速，也避开 nagare 自己的 8590。
const defaultListenPort = 47850

// TorrentConfig 是磁力边下边播的用户配置（决议 M3-2 / M3-3 / M3-6）。
type TorrentConfig struct {
	// Seeding：停止播放后是否继续做种。播放期间的分片交换是协议必需，
	// 与这个开关无关；它只决定「停止播放后要不要继续上传」，默认关。
	Seeding bool `json:"seeding"`
	// DisableSeedAfterDownload disables seeding after a download completes.
	// Zero value = enabled by default so existing state.json files inherit it.
	DisableSeedAfterDownload bool `json:"disableSeedAfterDownload,omitempty"`
	// Trackers 是用户自己追加的 tracker；内置那组见 torrentstream.DefaultTrackers。
	// 私有种子（.torrent 路径）一律不补 —— 给私有站种子补公共 tracker 会把
	// passkey 泄露给外部，导致封号。
	Trackers []string `json:"trackers,omitempty"`
	// DisableDefaultTrackers 关掉内置 tracker 组。零值 = 启用：这样老的 state.json
	// 升级上来直接享受内置列表，不用手动改设置。
	DisableDefaultTrackers bool `json:"disableDefaultTrackers,omitempty"`
	// DisableAutoUpdateTrackers disables automatic fetching/updating of public tracker lists.
	// Zero value = enabled by default when default trackers are enabled.
	DisableAutoUpdateTrackers bool `json:"disableAutoUpdateTrackers,omitempty"`
	// PeerFilterRuleURL specifies a remote peer-filter rule list URL (empty = built-in rules only).
	PeerFilterRuleURL string `json:"peerFilterRuleUrl,omitempty"`
	// PortForwarding：UPnP/NAT-PMP 自动端口映射，默认开（决议 M3-6：开箱连接质量优先）。
	PortForwarding bool `json:"portForwarding"`
	// ListenPort 是 BT 监听端口；0 表示交由系统随机分配。
	ListenPort int `json:"listenPort"`
	// DownloadDir 是「下载」按钮的落点（下完自动加进媒体库）；空串表示用默认目录。
	DownloadDir string `json:"downloadDir,omitempty"`
}

// DefaultTorrentConfig 是首次运行的默认值。
func DefaultTorrentConfig() TorrentConfig {
	return TorrentConfig{PortForwarding: true, ListenPort: defaultListenPort}
}

// clone 返回深拷贝（Trackers 切片不与内部共享）。
func (c TorrentConfig) clone() TorrentConfig {
	c.Trackers = cloneSlice(c.Trackers)
	return c
}

// TorrentConfig 读取磁力配置；从未配置过时返回默认值。
//
// 存成指针是为了把「没配过」和「显式关掉」分开：PortForwarding 默认为 true，
// 若用零值结构体表示缺席，老状态文件加载后会静默变成「关」。
func (s *Store) TorrentConfig() TorrentConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data.Torrent == nil {
		return DefaultTorrentConfig()
	}
	return s.data.Torrent.clone()
}

// UpdateTorrentConfig 在锁内读改写（避免分开 Get/Set 的丢失更新）。
func (s *Store) UpdateTorrentConfig(mutate func(c *TorrentConfig)) (TorrentConfig, error) {
	var out TorrentConfig
	err := s.write(func(d *Data) (bool, error) {
		c := DefaultTorrentConfig()
		if d.Torrent != nil {
			c = d.Torrent.clone()
		}
		mutate(&c)
		stored := c.clone()
		d.Torrent = &stored
		out = c.clone()
		return true, nil
	})
	if err != nil {
		return TorrentConfig{}, err
	}
	return out, nil
}
