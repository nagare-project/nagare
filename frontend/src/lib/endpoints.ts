import type { LibraryAssociation, LibraryMatch } from './associations'
import { ApiError, apiFetch, apiStream } from './api'

/**
 * 后端契约层。
 * M1：/api/library · /api/play · /api/player/* · /api/settings · /api/animego/*
 * M2：/api/search · /api/sources/*（声明式规则引擎）
 * M3：/api/torrent/*（磁力边下边播）
 * M4：/api/mpv/detect · /api/update* · /api/shutdown（打包后的运行时兜底）
 * 类型与 Go 侧信封 data 载荷一一对应；传输细节（token 头、信封解析、错误分类）
 * 全部由 lib/api.ts 的 apiFetch 承担，这里只做「路径 + 形状」。
 */

// ---------- 媒体库 ----------

/**
 * 一类被跳过的东西。reason 是稳定码（分组/断言用），message 与 recovery
 * 是给用户看的中文；两者都由后端给，前端不自己编文案。
 *
 * 现有的 reason：symlink · too-deep · too-small · unreadable-dir · stat-failed。
 * 后端加了新码这里不会红 —— 界面直接渲染 message/recovery，本来就不认识具体的码。
 */
export interface LibraryDropGroup {
  reason: string
  count: number
  message: string
  recovery: string
  /** 完整路径样本，后端每类最多给几条；count 才是真实数量 */
  samples: string[]
}

/** 一个库目录这次扫描跳过了什么。字段缺席 = 一个都没跳过（常态） */
export interface LibraryDrops {
  total: number
  groups: LibraryDropGroup[]
}

/** 用户添加的库文件夹；error 非空表示上次扫描该文件夹时出错（路径失效等） */
export interface LibraryFolder {
  id: string
  path: string
  addedAt: number
  error?: string
  /**
   * 上次扫描跳过了什么。缺席表示什么都没跳过 —— 那是常态，
   * 界面在这种时候【不出】任何提示。
   */
  dropped?: LibraryDrops
}

/** 单个视频文件的观看进度 */
export interface ItemProgress {
  positionSec: number
  durationSec: number
  completed: boolean
}

/** 库中的一个视频文件 */
export interface LibraryItem {
  fileId: string
  fileName: string
  /** 解析出的集号；解析不出（剧场版/花絮等）为 null，界面回退显示文件名 */
  episode: number | null
  /** main / sp / ova / ncop / nced / menu / bonus / movie / … */
  kind: string
  resolution: string | null
  /** 文件名里的字幕组（[ANi]、[LoliHouse]…）；同一集有多个版本时靠它区分 */
  group?: string | null
  sizeBytes: number
  /**
   * 可直接放进 <video src> 的本机地址；缺省表示媒体端点未挂载。
   * ⚠️ 后端不转码，能不能播完全取决于浏览器认不认这个编码 ——
   * HEVC / AV1 的 MKV 在多数浏览器上放不了。正常播放路径仍然是 mpv。
   */
  stream?: string
  progress: ItemProgress | null
}

/** 簇内分组（正片 / SP / NCOP…），items 已按 sortMode 排好序 */
export interface LibraryGroup {
  groupKey: string
  label: string
  sortMode: 'episode' | 'alpha'
  items: LibraryItem[]
}

/**
 * 一部作品的海报色阶：服务端按封面色相、固定的明度与彩度算好并做完 sRGB 色域映射的最终颜色
 * （DESIGN.md「海报色」一节）。客户端直接用这些 #rrggbb，不自己算颜色；
 * 字段为 null 或缺省时用 tokens.css 里 :root 上的中性值。
 * 以行内样式写在使用它的元素自身（卡片根、作品页 hero 根），不在 CSS 里从色相组装。
 */
export interface PosterTones {
  /** OKLCH 色相角（度，一位小数），调试用；界面只用下面的颜色 */
  hue: number
  /** --poster-tone：强调文字、图标、悬停态、主按钮的底 */
  tone: string
  /** --poster-tone-quiet：压低一档的小标签，最后一档能写字的颜色 */
  quiet: string
  /** --poster-tone-mid：边框、分隔线（非文字，只在 --bg 上 ≥ 3:1） */
  mid: string
  /** --poster-tone-low：tint 底、chip 填充（纯装饰） */
  low: string
  /** --poster-on-tone：以 tone 为底的主按钮上的字 */
  onTone: string
}

/** 一个「作品簇」：同一部番的所有文件归到一起 */
export interface LibraryCluster {
  clusterKey: string
  title: string
  season: number | null
  /** 归簇置信度 0–1；低于阈值且没认过作品时界面标「待确认」 */
  confidence: number
  episodeCount: number
  /** 簇内所有视频文件中最新的修改时间（毫秒时间戳）；旧后端未返回或空簇时缺省 */
  latestMtimeMs?: number
  /**
   * 可直接放进 <img src> 的本机封面地址；缺省表示【还没有图】。
   * 封面来自 animego 匹配：扫描后后台识别会给每个分组补上，识别完成之前、
   * 或上游没有这部番时就是没有。界面必须有无图版式。
   */
  cover?: string
  /** 用户手动认定的目录作品；缺省表示没认过，走自动匹配 */
  association?: LibraryAssociation
  /** 没认过时，自动匹配到的作品（扫描后的后台识别或播放前的匹配）；还没认出来时缺省 */
  matched?: LibraryMatch
  groups: LibraryGroup[]
  /** cover 那张封面的海报色阶；没有封面、颜色还没算出或封面是灰的时为 null */
  posterTones?: PosterTones | null
}

/** 「继续观看」的一张卡片（看过一点、又没看完的条目，按最近观看倒序） */
export interface ContinueItem {
  fileId: string
  title: string
  episodeTitle?: string
  episode: number | null
  episodeCount: number
  cover?: string
  banner?: string
  positionSec: number
  durationSec: number
  updatedAt: number
  posterTones?: PosterTones | null
}

/** 后台作品识别的进度：正在识别（或重扫后已排上队）、处于静默等待期、或上一轮暂停时才有 */
export interface LibraryIdentify {
  running: boolean
  done: number
  total: number
  /** 上一轮因为 animego 不可用而暂停的原因（后端到点自动重试） */
  error?: string
  /** 刚写入的文件还在 60 秒静默等待期，后端已定好时稍后自动识别 */
  waiting?: boolean
}

/** GET /api/library 的 data 载荷 */
export interface LibraryData {
  folders: LibraryFolder[]
  clusters: LibraryCluster[]
  continueWatching: ContinueItem[]
  scannedAt: number | null
  identify?: LibraryIdentify
}

/** 一次扫描的统计结果 */
export interface ScanStats {
  videos: number
  clusters: number
}

/** POST /api/library/folders 的 data 载荷 */
export interface AddFolderData {
  folder: { id: string; path: string; addedAt: number }
  stats: ScanStats
}

// ---------- 播放 ----------

export type DanmakuState = 'loading' | 'ok' | 'unmatched' | 'unavailable' | 'degraded' | 'none'

/** 弹幕装载状态：ok 时带条数，异常时带原因（reason 供 tooltip 展示） */
export interface DanmakuStatus {
  state: DanmakuState
  count?: number
  reason?: string
}

/** POST /api/play 的 data 载荷 */
export interface PlayData {
	/** 后端为这次媒体会话生成的稳定标识，用于匹配异步播放失败。 */
  fileId?: string
  /** 这次打开的 mpv 窗口的标识；窗口里切到上/下一集时 fileId 会变，它不变。旧后端不给。 */
  playbackId?: string
  title: string
  danmaku: DanmakuStatus
}

/**
 * 上一次「看完标记回写 animego 账号」失败的留痕。
 *
 * 只在失败时出现。它【不随播放结束消失】：失败发生在 mpv 已经退出之后，
 * 挂在会话上等于永远没人看得见 —— 用户以为这一集记上了，
 * 下次打开网站才发现没有，那时已经不知道是哪一集丢的。
 */
export interface SyncFailure {
  state: 'failed'
  /** 没记上的那个文件（只有它自己后来回写成功才清掉这条留痕） */
  fileId?: string
  title?: string
  episode?: number
  reason?: string
  /** 用户能做的一步动作 */
  recovery?: string
  at?: number
  /** 还没记到账号、补发会再试的集数；大于 0 时横幅给「重试」（lib/syncRetry.ts） */
  pending?: number
}

/**
 * 正在播放时的完整状态。
 * position / duration / paused 是 0 或 false 时后端不发（刚起播、没暂停的常态），缺席按 0 / false 读。
 */
export interface PlayingStatus {
  playing: true
  fileId: string
  title: string
  position?: number
  duration?: number
  paused?: boolean
  danmaku: DanmakuStatus
  sync?: SyncFailure
  playbackFailure?: PlaybackFailure
}

/** GET /api/player/status 的 data 载荷（判别联合：以 playing 收窄） */
export type PlayerStatus = PlayingStatus | { playing: false; sync?: SyncFailure; playbackFailure?: PlaybackFailure }

export interface PlaybackFailure {
  /** 失败时窗口里正在播的那个文件，可能已是同一窗口里切过去的后续集 */
  fileId: string
  /** 失败发生在哪个 mpv 窗口；旧后端不给 */
  playbackId?: string
  reason: string
  at: number
}

// ---------- 设置 ----------

/** 后端运行的操作系统（决定 mpv 安装引导与退出提示的措辞） */
export type Platform = 'darwin' | 'linux' | 'windows'

/** mpv 是怎么被找到的：显式配置 / 随包内置 / PATH / 各平台常见安装位置 */
/** embedded：桌面窗口里的进程内 libmpv（不需要另装 mpv） */
export type MpvSource = 'explicit' | 'bundled' | 'path' | 'known' | 'embedded'

/** found=false 时的安装引导（按平台生成）；windows 的 command 为空串（只给 url） */
export interface MpvInstallGuide {
  command: string
  url: string
  note: string
}

/** 桌面窗口里另外探测到的命令行 mpv（Nagare.app 内置的那个）：进度条缩略图靠它 */
export interface MpvCli {
  path: string
  version: string
  source: MpvSource
}

export interface MpvInfo {
  found: boolean
  /** 播放在 nagare 桌面窗口里的进程内 libmpv 上：恒为已就绪，没有路径、版本与安装指引 */
  embedded?: boolean
  /** 仅 embedded 时可能出现：缩略图用的命令行 mpv；没有它时进度条不出缩略图（播放照常） */
  cli?: MpvCli
  path?: string
  version?: string
  source?: MpvSource
  /** found=false 时的一句话提示 */
  hint?: string
  /** 仅 found=false 时出现 */
  install?: MpvInstallGuide
}

export interface AnimegoInfo {
  loggedIn: boolean
  email?: string
  baseUrl: string
}

/** GET /api/settings 的 data 载荷 */
/**
 * nagare 在后台以什么形态运行 —— 决定「关掉标签页后去哪里找它」的提示文案：
 * - `dock`：macOS .app，Dock 图标 + 菜单栏图标
 * - `menubar`：macOS 裸二进制（Homebrew），只有右上角菜单栏图标
 * - `tray`：Windows / Linux 系统托盘
 * - `window`：nagare 自己的桌面窗口（macOS：Dock + 菜单栏「流」；Windows：托盘）。关窗口不退出；
 *   同一个界面也可能开在外部浏览器里，措辞再看 `inDesktopWindow()`
 * - `none`：`--no-tray`、API-only 或没有托盘的桌面（退出只能靠设置页 / Ctrl+C）
 */
export type BackgroundMode = 'dock' | 'menubar' | 'tray' | 'window' | 'none'

export interface BackgroundInfo {
  mode: BackgroundMode
}

/**
 * 桌面窗口（播放在 nagare 自己的窗口里）此刻的状态。
 * fallback 非空：本来要用窗口、但用不了（Windows 上没有 WebView2 运行时，或者它起不来），退回了浏览器模式 ——
 * 界面在浏览器里、mpv 单独开窗口。内容是后端给的中文原因（含怎么装运行时）。
 */
export interface DesktopInfo {
  window: boolean
  fallback?: string
}

export interface SettingsData {
  version: string
  platform: Platform
  arch: string
  /** 配置 / state.json 所在目录 */
  dataDir: string
  /** 日志文件路径（「复制诊断信息」的落点） */
  logPath: string
  mpv: MpvInfo
  animego: AnimegoInfo
  /** 磁力边下边播的当前配置与缓存占用（M3）；不带磁力的构建（移动端）没有这一项 */
  torrent?: TorrentSettings
  /** 播放器设置（画质增强） */
  player: PlayerSettings
  /** 后台形态（界面顶部「关掉标签页不会退出」提示条据此措辞） */
  background: BackgroundInfo
  /** 桌面窗口的状态；旧后端没有这个字段 */
  desktop?: DesktopInfo
  /** 封面缓存的占用；这次运行没有封面缓存时为 null，旧后端没有这个字段 */
  coverCache?: CoverCacheInfo | null
}

/** 封面缓存（发现页、媒体库的海报图）的占用；超过 maxBytes 时后台从最久没用的开始删 */
export interface CoverCacheInfo {
  bytes: number
  count: number
  maxBytes: number
}

/** POST /api/cover-cache/clear 的结果：清完之后的占用；skipped 是正在显示、这次没删掉的张数 */
export interface CoverCacheClearResult extends CoverCacheInfo {
  skipped: number
}

// ---------- 播放器设置 ----------

/** Anime4K 实时超分：off 关 · fast 标准（核显 / 低端独显）· hq 高质量（中高端独显） */
export type Anime4KPreset = 'off' | 'fast' | 'hq'

export interface PlayerSettings {
  anime4k: Anime4KPreset
}

/** POST /api/player/config 的结果：applied 表示已经套到正在播放的窗口上（没在播就是 false） */
export interface PlayerConfigResult extends PlayerSettings {
  applied: boolean
  /** 设置存下了，但正在播的窗口没换成功（中文，可直接展示） */
  applyError?: string
}

export function updatePlayerConfig(patch: Partial<PlayerSettings>): Promise<PlayerConfigResult> {
  return requestJson<PlayerConfigResult>('/api/player/config', 'POST', patch)
}

// ---------- 更新（M4 阶段 A：只提示；阶段 B：一键更新） ----------

/**
 * 这个安装是怎么装的 —— 决定能不能一键更新：
 * - `app-bundle`：macOS 的 `.app`（整包替换）
 * - `direct`：Windows 安装包 / 便携版、Linux 裸 tar.gz（替换二进制）
 * - `package`：deb / rpm / brew —— 归包管理器管，nagare 不能自己动
 * - `unknown`：认不出来，保守当作不能自更新
 */
export type SelfUpdateChannel = 'app-bundle' | 'direct' | 'package' | 'unknown'

/** 这个安装能不能自更新（GET /api/update 的 selfUpdate 字段） */
export interface SelfUpdateInfo {
  supported: boolean
  channel: SelfUpdateChannel
  /** supported=false 时的中文原因与用户该做什么；后端可能不给，界面要有兜底 */
  reason?: string
  /** 将被替换的东西（二进制路径或 .app 路径），给用户看清楚要动哪里 */
  target: string
}

/** GET /api/update · POST /api/update/check · POST /api/update/config 共用的 data 载荷 */
export interface UpdateView {
  /** 是否开启自动检查（每天最多向 GitHub 查一次） */
  enabled: boolean
  current: string
  /** 尚未检查过时为空串 */
  latest: string
  available: boolean
  /** 新版本的下载页；未检查过时为空串 */
  url: string
  /** 上次检查的时间戳；从未检查过为 null */
  checkedAt: number | null
  /** 上次检查失败的中文原因；成功为空串 */
  error: string
  /** 这个安装能不能一键更新（M4 阶段 B） */
  selfUpdate: SelfUpdateInfo
}

/** POST /api/update/apply 的 data 载荷 */
export interface ApplyUpdateData {
  /** 已经装好的新版本号；调用方拿它跟 /api/health 的版本比对，判断新进程起来了没 */
  version: string
}

// ---------- 请求函数 ----------

/**
 * 带 JSON body 的变更请求（apiFetch 会在此基础上补 token 头）。
 * signal 只有长耗时请求用得上（磁力起播可能跑一两分钟，用户取消时要真正掐断连接，
 * 否则浏览器每域名 6 条并发很快被挂起的请求占满，连状态轮询都发不出去）。
 */
function requestJson<T>(
  path: string,
  method: 'POST' | 'PUT' | 'DELETE',
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  return apiFetch<T>(path, {
    method,
    ...(signal === undefined ? {} : { signal }),
    ...(body === undefined
      ? {}
      : { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }),
  })
}

export function fetchLibrary(): Promise<LibraryData> {
  return apiFetch<LibraryData>('/api/library')
}

export function addLibraryFolder(path: string): Promise<AddFolderData> {
  return requestJson<AddFolderData>('/api/library/folders', 'POST', { path })
}

export function removeLibraryFolder(id: string): Promise<void> {
  return requestJson<Record<string, never>>(
    `/api/library/folders/${encodeURIComponent(id)}`,
    'DELETE',
  ).then(() => undefined)
}

export function rescanLibrary(): Promise<{ stats: ScanStats }> {
  return requestJson<{ stats: ScanStats }>('/api/library/rescan', 'POST')
}

export function playFile(fileId: string): Promise<PlayData> {
  return requestJson<PlayData>('/api/play', 'POST', { fileId })
}

export function fetchPlayerStatus(): Promise<PlayerStatus> {
  return apiFetch<PlayerStatus>('/api/player/status')
}

export function stopPlayer(): Promise<void> {
  return requestJson<Record<string, never>>('/api/player/stop', 'POST').then(() => undefined)
}

export function pausePlayer(paused: boolean): Promise<void> {
  return requestJson<Record<string, never>>('/api/player/pause', 'POST', { paused }).then(
    () => undefined,
  )
}

export function fetchSettings(): Promise<SettingsData> {
  return apiFetch<SettingsData>('/api/settings')
}

export function clearCoverCache(): Promise<CoverCacheClearResult> {
  return requestJson<CoverCacheClearResult>('/api/cover-cache/clear', 'POST')
}

export function animegoLogin(email: string, password: string): Promise<{ user: { email: string } }> {
  return requestJson<{ user: { email: string } }>('/api/animego/login', 'POST', {
    email,
    password,
  })
}

export function animegoLogout(): Promise<void> {
  return requestJson<Record<string, never>>('/api/animego/logout', 'POST').then(() => undefined)
}

/** GET /api/fs/dirs 的一项：只有目录名与绝对路径，后端从不列文件 */
export interface DirEntry {
  name: string
  path: string
}

/** GET /api/fs/dirs 的 data 载荷；path 为空表示「常用位置」（主目录、影片、下载、外接硬盘） */
export interface DirListing {
  path: string
  /** 上一级；已在常用位置或文件系统根时为空串 */
  parent: string
  dirs: DirEntry[]
  /** 子目录超过上限被截断 */
  truncated: boolean
}

/** 本机目录浏览：添加媒体库文件夹时逐层点选，不必手敲绝对路径 */
export function browseDirs(path: string, signal?: AbortSignal): Promise<DirListing> {
  return apiFetch<DirListing>(`/api/fs/dirs?path=${encodeURIComponent(path)}`, { signal })
}

/** POST /api/fs/pick-dir 的 data 载荷 */
export interface PickDirResult {
  /** 当前平台是否支持系统原生文件夹选择框；false 时回退到内嵌目录浏览 */
  supported: boolean
  /** 用户是否取消了选择 */
  cancelled: boolean
  /** 选中的文件夹绝对路径；取消或不支持时缺省 */
  path?: string
}

/** 调起系统原生文件夹选择框（macOS）；不支持的平台返回 supported: false */
export async function pickDir(opts?: { initialDir?: string; prompt?: string }): Promise<PickDirResult> {
  return requestJson<PickDirResult>('/api/fs/pick-dir', 'POST', opts ?? {})
}

/** 重新探测 mpv（用户装完后不用重启）；返回与 settings.mpv 同构的结果 */
export function redetectMpv(): Promise<MpvInfo> {
  return requestJson<MpvInfo>('/api/mpv/detect', 'POST')
}

export function fetchUpdate(): Promise<UpdateView> {
  return apiFetch<UpdateView>('/api/update')
}

/** 立即向 GitHub Releases 查一次；查询失败不抛，落在返回值的 error 字段里 */
export function checkUpdate(): Promise<UpdateView> {
  return requestJson<UpdateView>('/api/update/check', 'POST')
}

export function setUpdateEnabled(enabled: boolean): Promise<UpdateView> {
  return requestJson<UpdateView>('/api/update/config', 'POST', { enabled })
}

/**
 * 一键更新：后端下载归档 → minisign 验签 → 按 sha256 校验 → 解包 → 原子替换。
 *
 * **这是一个阻塞请求**：要下 20–120MB 再校验解包，几十秒到几分钟都正常。
 * 响应返回后后端会在约一秒内**重启自己**，期间所有请求都会失败 ——
 * 由调用方轮询 /api/health 等它带着新版本号回来。
 *
 * 刻意不接 signal：替换到一半掐断连接并不会让后端回滚，只会让用户以为取消了。
 */
export function applyUpdate(): Promise<ApplyUpdateData> {
  return requestJson<ApplyUpdateData>('/api/update/apply', 'POST')
}

/** 让后端进程退出；响应后约 100ms 进程结束，之后页面的任何请求都会失败 */
export function shutdownNagare(): Promise<void> {
  return requestJson<Record<string, never>>('/api/shutdown', 'POST').then(() => undefined)
}

// ---------- 磁力搜索 · 源管理（M2） ----------

/**
 * 一个源在一次搜索 / 自检里的结局（决议 CQ3：零结果 ≠ 规则失效）。
 * - ok：上游正常，解出 count 条
 * - zero：上游正常，确实没有结果
 * - dead：上游有条目但规则一条都解不出 —— 界面必须显示「源异常」而不是「无结果」
 * - failed：网络 / HTTP / 解码失败
 * - disabled：用户已禁用，本次没有请求
 */
export type SourceState = 'ok' | 'zero' | 'dead' | 'failed' | 'disabled'

export interface SourceOutcome {
  /** 规则 id */
  source: string
  state: SourceState
  /** 解出的条数 */
  count: number
  /** 上游原始条数（解析前） */
  rawCount: number
  /** 被丢弃的条数（缺关键字段等） */
  dropped: number
  /** 全空的可选字段名（规则可能漏了这些字段的选择器） */
  fieldGaps?: string[]
  /** 中文原因（给用户看） */
  reason?: string
  /** 技术细节（挂 tooltip） */
  detail?: string
  latencyMs: number
}

/** 一条磁力搜索结果 */
export interface SearchItem {
  title: string
  magnet: string
  /** 人类可读的体积串，后端原样透传；可为空串 */
  size: string
  fansub: string | null
  /** 原样字符串，界面不猜格式 */
  date: string | null
  /** 来源规则 id */
  source: string
  provider?: string
  seeders?: number
  infohash?: string
  /** 标题里解析出的集号；解析不出则缺席 */
  episode?: number
  /** 分组用的字幕组名：规则给的 fansub 优先，没有才用标题里解析的发布组 */
  group?: string
  resolution?: string
  /** main / sp / op / ed …，合集与特典靠它区分 */
  kind?: string
  /** 来源给的 .torrent 地址；有就优先用它播放（自带 info 与 tracker，不用等元数据） */
  torrentUrl?: string
  /** 标题里解析出的季数；没写则缺席（按第 1 季理解） */
  season?: number
  /** 合集标题写明的集号区间（kind 为 batch 时才可能有；编号是发布自己的，跨季连续编号要换算） */
  episodeRange?: { low: number; high: number }
  /** 来源插件指明的种子内文件下标：合集里哪个文件就是这一集，播放时跳过选集 */
  fileIndex?: number
}

/** GET /api/search?q= 的 data 载荷 */
export interface SearchResult {
  query: string
  items: SearchItem[]
  sources: SourceOutcome[]
}

/** 已加载的一条规则（源） */
export interface SourceInfo {
  id: string
  name: string
  homepage: string
  enabled: boolean
  capabilities: { seeders: boolean; priority: number }
  /** 规则是否自带探活关键词；false 时「自检」不可用 */
  hasSelfTest: boolean
}

/** 规则来源配置与加载状态 */
export interface RulesInfo {
  /** 规则仓库的 HTTPS 地址；空串表示未配置 */
  remoteUrl: string
  /** 本机规则目录（开发用）；空串表示未配置 */
  localDir: string
  /** 实际生效的规则目录 */
  dir: string
  loaded: number
  /** 加载失败的规则文件及原因，非空必须让人看见 */
  errors: string[]
  lastLoadedAt: number | null
  lastSyncAt: number | null
}

/** GET /api/sources 的 data 载荷 */
export interface SourcesData {
  sources: SourceInfo[]
  rules: RulesInfo
}

/** POST /api/sources/reload 的 data 载荷 */
export interface ReloadResult {
  loaded: number
  errors: string[]
}

/** POST /api/sources/sync 的 data 载荷 */
export interface SyncResult {
  added: number
  updated: number
  removed: number
  errors: string[]
}

/** POST /api/sources/config 的 body：字段均可选，缺席表示不改（当前表单总是两项都发） */
export interface RulesConfigPatch {
  remoteUrl?: string
  localDir?: string
}

/** 关键词搜索；q 走 encodeURIComponent（中文 / `&` / `#` 都不能裸露在 query 里） */
/** 磁力选集附带的作品身份：有集号时后端会再向来源插件要 BT 候选（只要 torrent） */
export interface MagnetSearchContext {
  episode: number
  /** 这一集在跨季连续编号下的编号（第二季第 3 集在字幕组那里可能叫 15）；后端按两种编号各问一次插件 */
  absolute?: number
  anilistId?: number
  bgmId?: number
  year?: number
  /** 目录里的其他标题（原名/英文名），插件按它们再搜一遍 */
  altTitles?: string[]
}

/** 只搜本机规则时的选项：altTitles 是同一部作品的其他写法，规则按每种写法各搜一次再合并 */
export interface MagnetTitleOptions {
  altTitles?: string[]
}

function magnetContextParams(context: MagnetSearchContext | MagnetTitleOptions): string[] {
  const params: string[] = []
  if ('episode' in context) {
    params.push(`episode=${context.episode}`)
    if (context.absolute !== undefined && context.absolute !== context.episode) params.push(`absolute=${context.absolute}`)
    if (context.anilistId !== undefined) params.push(`anilist=${context.anilistId}`)
    if (context.bgmId !== undefined && context.bgmId > 0) params.push(`bgm=${context.bgmId}`)
    if (context.year !== undefined) params.push(`year=${context.year}`)
  }
  for (const title of context.altTitles ?? []) params.push(`title=${encodeURIComponent(title)}`)
  return params
}

/**
 * GET /api/search/plugin 的 NDJSON 事件：范围 / 条目 / 来源结果 / 结束。
 * 首行 scope：all 表示插件按作品搜回了整部作品的全部发布（换集不必重问），episode 表示只含请求那一集。
 */
export type PluginSearchEvent =
  | { event: 'scope'; scope: 'all' | 'episode' }
  | { event: 'item'; item: SearchItem }
  | { event: 'outcome'; outcome: SourceOutcome }
  | { event: 'done' }

/**
 * 只问来源插件的 BT 来源，逐条返回。选集窗口先用 searchMagnets（本机规则，不到一秒）
 * 把列表摆出来，再把这里的条目追加进去——最慢的站点不再拖住整个列表。
 */
export async function streamPluginMagnets(
  query: string,
  context: MagnetSearchContext,
  onEvent: (event: PluginSearchEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const params = [`q=${encodeURIComponent(query)}`, ...magnetContextParams(context)]
  const response = await apiStream(`/api/search/plugin?${params.join('&')}`, { signal })
  if (!response.headers.get('Content-Type')?.toLowerCase().includes('application/x-ndjson') || response.body === null) {
    throw new ApiError('插件搜索返回了意外的响应格式', response.status)
  }
  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  const consume = (line: string): void => {
    if (line.trim() === '') return
    const parsed: unknown = JSON.parse(line)
    if (!isRecord(parsed) || typeof parsed.event !== 'string') throw new ApiError('插件搜索返回了无效事件', response.status)
    if (parsed.event === 'scope' && (parsed.scope === 'all' || parsed.scope === 'episode')) onEvent({ event: 'scope', scope: parsed.scope })
    else if (parsed.event === 'item' && isRecord(parsed.item)) onEvent({ event: 'item', item: parsed.item as unknown as SearchItem })
    else if (parsed.event === 'item' && isRecord(parsed.outcome)) onEvent({ event: 'outcome', outcome: parsed.outcome as unknown as SourceOutcome })
    else if (parsed.event === 'done') onEvent({ event: 'done' })
  }
  while (true) {
    const { value, done } = await reader.read()
    pending += decoder.decode(value, { stream: !done })
    const lines = pending.split('\n')
    pending = lines.pop() ?? ''
    for (const line of lines) consume(line)
    if (done) break
  }
  consume(pending)
}

export function searchMagnets(query: string, context?: MagnetSearchContext | MagnetTitleOptions): Promise<SearchResult> {
  const params = [`q=${encodeURIComponent(query)}`, ...(context === undefined ? [] : magnetContextParams(context))]
  return apiFetch<SearchResult>(`/api/search?${params.join('&')}`)
}

export function fetchSources(): Promise<SourcesData> {
  return apiFetch<SourcesData>('/api/sources')
}

export function setSourceEnabled(id: string, enabled: boolean): Promise<void> {
  return requestJson<Record<string, never>>(
    `/api/sources/${encodeURIComponent(id)}/enabled`,
    'POST',
    { enabled },
  ).then(() => undefined)
}

/** 用规则自带的关键词探活，返回与搜索同构的 SourceOutcome */
export function selfCheckSource(id: string): Promise<SourceOutcome> {
  return requestJson<SourceOutcome>(`/api/sources/${encodeURIComponent(id)}/selfcheck`, 'POST')
}

export function reloadSources(): Promise<ReloadResult> {
  return requestJson<ReloadResult>('/api/sources/reload', 'POST')
}

export function updateRulesConfig(patch: RulesConfigPatch): Promise<RulesInfo> {
  return requestJson<RulesInfo>('/api/sources/config', 'POST', patch)
}

// ---------- 本地来源插件（Plugin API v1） ----------

export interface SourcePluginConfig {
  enabled: boolean
  executable: string
  root: string
  /** 把路径换回安装包捆绑的插件 */
  useBundled?: boolean
}

/** 安装包捆绑的插件（引擎 + 只含 BT 规则的 repo）；没捆时缺席 */
export interface BundledPluginView {
  executable: string
  root: string
  /** 当前配置用的就是捆绑的这一份 */
  active: boolean
}

export interface SourcePluginManifest {
  id: string
  name: string
  version: string
  protocolVersions: number[]
  sourceSchemaVersions: number[]
  capabilities: string[]
}

export interface SourcePluginStatus {
  phase: 'disabled' | 'starting' | 'ready' | 'stopped' | 'failed'
  url?: string
  manifest?: SourcePluginManifest
  error?: string
  startedAt?: number
}

export interface PluginSource {
  id: string
  name: string
  kind: string
  tier: number
  version: string
  enabled: boolean
  status: 'healthy' | 'degraded' | 'unavailable' | 'interactive_required' | 'disabled'
  capabilities: string[]
}

/** GET /api/source-plugin 里的已存配置：没填过的路径后端不发（缺席按空串读） */
export interface SourcePluginConfigView {
  enabled: boolean
  executable?: string
  root?: string
}

export interface SourcePluginView {
  config: SourcePluginConfigView
  status: SourcePluginStatus
  sources: PluginSource[]
  sourcesError?: string
  bundled?: BundledPluginView
}

export interface SourceResolveRequest {
  schema: 'nagare-resolve-request/v1'
  subject: {
    ids: Record<string, string>
    titles: string[]
    season?: number
    year?: number
  }
  episode: {
    id?: string
    number: string
    absolute?: number
    airDate?: string
    title?: string
  }
  preferences?: {
    subtitleLanguages?: string[]
    maxResolution?: string
    preferredTransports?: string[]
  }
}

export interface SourceCandidate {
  schema: 'nagare-candidate/v1'
  id: string
  sourceId: string
  tier: number
  matchConfidence: number
  match: {
    basis: string[]
    subjectTitle?: string
    episodeNumber?: number
    evidence?: string
  }
  transport: {
    type: 'hls' | 'http' | 'torrent'
    url?: string
    headers?: Record<string, string>
    expiresAt?: number
    magnet?: string
    infoHash?: string
    torrentUrl?: string
    fileIndex?: number
    trackers?: string[]
  }
  metadata: {
    resolution?: string
    subtitleLanguages?: string[]
    channel?: string
    channelTier?: number
    episode?: number
    fansub?: string
    sizeBytes?: number
    seeders?: number
    publishedAt?: string
    /** 来源上的原始发布标题（BT 条目）：字幕组、清晰度、字幕语言都写在里面 */
    title?: string
  }
}

export type SourcePluginEvent =
  | { event: 'candidate'; candidate: SourceCandidate }
  | { event: 'source_error'; sourceId: string; category: string; message: string; retryable: boolean }
  | { event: 'done'; queried: number; succeeded: number; failed: number; durationMs: number }
  | { event: 'host_error'; message: string; afterEvents: number }

export function fetchSourcePlugin(signal?: AbortSignal): Promise<SourcePluginView> {
  return apiFetch<SourcePluginView>('/api/source-plugin', signal === undefined ? undefined : { signal })
}

export function updateSourcePluginConfig(config: SourcePluginConfig): Promise<SourcePluginView> {
  return requestJson<SourcePluginView>('/api/source-plugin/config', 'POST', config)
}

/** 逐行消费候选流；单行上限与后端插件契约同为 1 MiB。 */
export async function streamSourceCandidates(
  request: SourceResolveRequest,
  onEvent: (event: SourcePluginEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const response = await apiStream('/api/source-plugin/candidates', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(request),
    signal,
  })
  if (!response.headers.get('Content-Type')?.toLowerCase().includes('application/x-ndjson')) {
    throw new ApiError('来源插件返回了意外的响应格式', response.status)
  }
  if (response.body === null) {
    throw new ApiError('来源插件没有返回候选流', response.status)
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  let doneSeen = false

  const consume = (line: string): void => {
    if (line.trim() === '') return
    let parsed: unknown
    try {
      parsed = JSON.parse(line)
    } catch (cause) {
      throw new ApiError('来源插件返回了无效的候选事件', response.status, { cause })
    }
    const event = parseSourcePluginEvent(parsed)
    if (event.event === 'host_error') throw new ApiError(event.message, response.status)
    if (doneSeen) throw new ApiError('来源插件在完成后仍返回了事件', response.status)
    onEvent(event)
    if (event.event === 'done') doneSeen = true
  }

  while (true) {
    const { value, done } = await reader.read()
    pending += decoder.decode(value, { stream: !done })
    if (pending.length > 1024 * 1024 && !pending.includes('\n')) {
      await reader.cancel()
      throw new ApiError('来源插件的单条候选事件过大', response.status)
    }
    const lines = pending.split('\n')
    pending = lines.pop() ?? ''
    for (const line of lines) {
      if (line.length > 1024 * 1024) {
        await reader.cancel()
        throw new ApiError('来源插件的单条候选事件过大', response.status)
      }
      consume(line)
    }
    if (done) break
  }
  consume(pending)
  if (!doneSeen) throw new ApiError('来源插件的候选流未正常完成', response.status)
}

// identity 是目录里的作品身份：在线媒体没有文件指纹，弹幕只能靠标题匹配，
// 后端用 anilistId 校验没有命中同名的另一部作品，主标题失手时再拿别名试。
export interface SourcePlaybackIdentity {
  anilistId: number
  altTitles: string[]
}

export function playSourceCandidate(
  candidate: SourceCandidate,
  title: string,
  episode: number,
  identity: SourcePlaybackIdentity,
): Promise<PlayData> {
  return requestJson<PlayData>('/api/source-plugin/play', 'POST', {
    candidate, title, episode, anilistId: identity.anilistId, altTitles: identity.altTitles,
  })
}

function parseSourcePluginEvent(value: unknown): SourcePluginEvent {
  if (!isRecord(value) || typeof value.event !== 'string') {
    throw new ApiError('来源插件返回了未知事件', 200)
  }
  switch (value.event) {
    case 'candidate':
      if (!isCandidate(value.candidate)) break
      return { event: 'candidate', candidate: value.candidate }
    case 'source_error':
      if (typeof value.sourceId !== 'string' || typeof value.category !== 'string' ||
          typeof value.message !== 'string' || typeof value.retryable !== 'boolean') break
      return { event: 'source_error', sourceId: value.sourceId, category: value.category, message: value.message, retryable: value.retryable }
    case 'done':
      if (![value.queried, value.succeeded, value.failed, value.durationMs].every(item => typeof item === 'number')) break
      return { event: 'done', queried: value.queried as number, succeeded: value.succeeded as number, failed: value.failed as number, durationMs: value.durationMs as number }
    case 'host_error':
      if (typeof value.message !== 'string' || typeof value.afterEvents !== 'number') break
      return { event: 'host_error', message: value.message, afterEvents: value.afterEvents }
  }
  throw new ApiError('来源插件返回了格式错误的事件', 200)
}

function isCandidate(value: unknown): value is SourceCandidate {
  if (!isRecord(value) || value.schema !== 'nagare-candidate/v1' || typeof value.id !== 'string' ||
      typeof value.sourceId !== 'string' || typeof value.tier !== 'number' ||
      typeof value.matchConfidence !== 'number' || !isRecord(value.match) ||
      !Array.isArray(value.match.basis) || !value.match.basis.every(item => typeof item === 'string') ||
      !isRecord(value.transport) || !['hls', 'http', 'torrent'].includes(String(value.transport.type)) ||
      !isRecord(value.metadata)) return false
  return true
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/** 从 remoteUrl 拉取规则；remoteUrl 为空时后端 400（中文报错原样透出） */
export function syncSources(): Promise<SyncResult> {
  return requestJson<SyncResult>('/api/sources/sync', 'POST')
}

// ---------- 磁力边下边播（M3） ----------

/** 种子里的一个文件（需要用户选集时由 /api/torrent/play 返回） */
export interface TorrentFile {
  index: number
  name: string
  /** 种子内的相对路径（同名文件靠它区分） */
  path: string
  sizeBytes: number
  /** 解析链解出的集号；解析不出为 null，界面留空 */
  episode: number | null
}

/**
 * 一次磁力播放会话所处的阶段：
 * idle 无会话 · metadata 等元数据（找分享者）· selecting 等用户选集 ·
 * buffering 起播缓冲 · ready 缓冲够了，正在交给 mpv
 */
export type TorrentPhase = 'idle' | 'metadata' | 'selecting' | 'buffering' | 'ready'

/** GET /api/torrent/status 的 data 载荷 */
export interface TorrentStatus {
  /** false 表示后端当前没有活动的磁力会话 */
  active: boolean
  phase: TorrentPhase
  /** 种子名 */
  name?: string
  /** 已选中的文件名 */
  fileName?: string
  infohash?: string
  peers: number
  seeders: number
  /** 字节/秒 */
  downRate: number
  upRate: number
  /** 0–1，起播缓冲进度 */
  buffered: number
  /** 0–1，所选文件已完成比例 */
  progress: number
  cacheBytes: number
  seeding: boolean
  /**
   * 会话已经发生、但不体现在 /api/torrent/play 返回值里的失败中文提示。
   * 目前只有「播放开始之后的分片写盘失败」会走这里 —— 那时没有任何请求在等着
   * 接这个错误，只有轮询看得见，否则用户只会看到进度不动了。
   */
  error?: string
}

/** POST /api/torrent/play 的 body；Plugin API v1 的 BT 候选可以给 magnet 或 .torrent URL。 */
export type TorrentPlayRequest = ({ magnet: string; torrentUrl?: never } | { magnet?: never; torrentUrl: string }) & {
  title?: string
  /**
   * 合集里定位文件用的集号：作品页按用户选的那一集、单集发布按条目自己的集号给。
   * 缺席时后端从 `title` 派生（合集标题除外：「[01-28]」会被读成第 1 集）。
   */
  episodeHint?: number
  seasonHint?: number
  /** 同一集在跨季连续编号下的编号（第二季第 3 集在合集里叫 15）；只与 episodeHint 一起用 */
  altEpisodeHint?: number
  /** 用户在选集弹窗里选定的文件序号（第二次请求才带） */
  fileIndex?: number
  /** 来源插件指明的文件序号：只是建议，指得不对时后端照常按集号选或弹选集 */
  suggestedFileIndex?: number
  /**
   * 用户在哪部目录作品里点的播放：只在本机用来校验弹幕匹配没有认成别的作品。
   * 磁力本身从不发给 animego。搜索页播放不带。
   */
  anilistId?: number
  /** 那部作品的目录标题（主标题、原名、英文名），文件名里的标题匹配失手时再试 */
  titles?: string[]
}

/**
 * POST /api/torrent/play 的 data 载荷（判别联合：以 needSelection 收窄）。
 * needSelection=true 时后端保留着种子等用户选集 —— 用户放弃时必须 POST /api/torrent/stop 释放。
 */
export type TorrentPlayData =
  | { needSelection: true; files: TorrentFile[] }
  /**
   * fileId / playbackId 用来认领播放会话结束时 /api/player/status 里属于这一次的失败；
   * playbackId 标识 mpv 窗口，窗口里切到合集的后续集时 fileId 会变而它不变。
   */
  | { needSelection: false; fileId?: string; playbackId?: string; title: string; danmaku: DanmakuStatus }

/** 本机磁力网络环境诊断结果 */
export interface TorrentDiagnostics {
  ipv6Available: boolean
  proxyDetected: boolean
  proxyBypassHint: string
}

/** 当前启用的磁力引擎（引擎未启用时为空串） */
export type TorrentEngine = 'rqbit' | 'anacrolix' | ''

/** 磁力配置与缓存占用（GET /api/settings 的 torrent 字段） */
export interface TorrentSettings {
  /**
   * 磁力引擎是否可用；false 表示引擎启动失败（磁盘 / 端口问题），
   * 此时所有 /api/torrent/* 返回 503。降级运行可以，但必须让用户看见。
   */
  enabled: boolean
  /** 停止播放后是否继续上传；播放期间的分片交换是 BT 协议必需的，不受此开关影响（保留兼容旧客户端） */
  seeding: boolean
  /** 下载完成并加入媒体库后是否继续做种（默认开启；关闭后会立即停止所有正在做种的任务） */
  seedAfterDownload: boolean
  /** 用户自己追加的 tracker（内置组之外）；只补给公开种子 */
  trackers: string[]
  /** 是否启用内置的公共 tracker 组（默认开；关掉后只剩用户自填的） */
  useDefaultTrackers: boolean
  /** 内置公共 tracker 组的内容，只读展示 */
  defaultTrackers: string[]
  /** 是否自动更新公共 tracker 列表 */
  autoUpdateTrackers: boolean
  /** 远程 Peer 过滤规则列表地址（https://，留空表示仅使用内置规则） */
  peerFilterRuleUrl: string
  /** UPnP / NAT-PMP 自动端口映射 */
  portForwarding: boolean
  listenPort: number
  cacheDir: string
  cacheBytes: number
  /** 「下载」按钮的落点：种子完整下到这里，下完自动加进媒体库 */
  downloadDir: string
  /** 设置里没填，用的是默认目录（用户「下载」文件夹下的 nagare） */
  downloadDirIsDefault: boolean
  /** 端口 / 映射类改动要重启 nagare 才生效（改过、还没重启时为 true） */
  restartRequired: boolean
  /** 当前启用的磁力引擎 */
  engine: TorrentEngine
  /** 若从 rqbit 回退到 anacrolix，这里记录回退原因（无回退时为空串） */
  engineFallbackReason: string
  /** 本机网络环境诊断（IPv6 可用性与代理检测） */
  diagnostics: TorrentDiagnostics
}

/** POST /api/torrent/config 的 data 载荷：与设置载荷里的 torrent 一项同形（配置全量 + 是否需要重启才生效） */
export type TorrentConfigData = TorrentSettings

/** POST /api/torrent/config 的 body：字段均可选，缺席表示不改 */
export interface TorrentConfigPatch {
  seeding?: boolean
  seedAfterDownload?: boolean
  trackers?: string[]
  useDefaultTrackers?: boolean
  autoUpdateTrackers?: boolean
  peerFilterRuleUrl?: string
  portForwarding?: boolean
  listenPort?: number
  /** 空串表示恢复默认目录；只影响之后的新下载 */
  downloadDir?: string
}

/**
 * 发起磁力播放。**这是一个阻塞请求**：要等元数据 + 起播缓冲，10 秒到 2 分钟都正常，
 * 期间由调用方轮询 /api/torrent/status 显示进展。signal 用于用户取消时掐断连接。
 */
export function startTorrentPlay(
  request: TorrentPlayRequest,
  signal?: AbortSignal,
): Promise<TorrentPlayData> {
  return requestJson<TorrentPlayData>('/api/torrent/play', 'POST', request, signal)
}

export function fetchTorrentStatus(): Promise<TorrentStatus> {
  return apiFetch<TorrentStatus>('/api/torrent/status')
}

/** 停止当前磁力会话并释放种子（取消缓冲 / 停止播放 / 放弃选集都走这里） */
export function stopTorrent(): Promise<void> {
  return requestJson<Record<string, never>>('/api/torrent/stop', 'POST').then(() => undefined)
}

export function clearTorrentCache(): Promise<{ cacheBytes: number }> {
  return requestJson<{ cacheBytes: number }>('/api/torrent/cache/clear', 'POST')
}

export function updateTorrentConfig(patch: TorrentConfigPatch): Promise<TorrentConfigData> {
  return requestJson<TorrentConfigData>('/api/torrent/config', 'POST', patch)
}

// ---------- 磁力下载（完整下到下载目录，下完进媒体库；与边下边播互不相干） ----------

/** metadata 找分享者 / 等种子信息 · downloading 下载中 · done 下完并挪进下载目录 · failed 不会自己恢复 */
export type DownloadState = 'metadata' | 'downloading' | 'done' | 'failed'

export type DownloadPhase =
  | 'metadata'
  | 'queued'
  | 'checking'
  | 'downloading'
  | 'paused'
  | 'verified'
  | 'committing'
  | 'done'
  | 'failed'
  | 'removing'

/** GET /api/downloads 里的一条任务：持久化的记录加上正在下的实时进度 */
export interface DownloadTask {
  /** infohash（小写十六进制），同一个种子只有一条 */
  id: string
  /** 发起时的发布标题 */
  title: string
  /** 种子信息里的名字；拿到种子信息前缺席 */
  name?: string
  /** 这条任务的下载目录 */
  root: string
  /** 发起时给的磁力链接或 .torrent 地址（二选一） */
  magnet?: string
  torrentUrl?: string
  state: DownloadState
  /** failed 时的原因（中文，可直接展示） */
  error?: string
  /** 总大小（字节）；拿到种子信息前缺席 */
  size?: number
  /** 下完后挪进下载目录的落点 */
  paths?: string[]
  addedAt: number
  completedAt?: number
  bytesDone: number
  peers: number
  seeders: number
  downRate: number
  /** v2 下载器扩展字段（旧任务缺席） */
  phase?: DownloadPhase
  errorCode?: string
  pendingAction?: string
  canPause?: boolean
  canResume?: boolean
  canSelect?: boolean
  selectionRev?: number
  exported?: boolean
  seeding?: boolean
  upRate?: number
  uploadedBytes?: number
  canStopSeeding?: boolean
}

export interface DownloadFileItem {
  fileIdx: number
  name: string
  length: number
  selected: boolean
}

export interface DownloadFilesData {
  selectionRev: number
  files: DownloadFileItem[]
}

export interface DownloadsData {
  downloads: DownloadTask[]
  /** 新下载会落到的目录 */
  dir: string
}

export function fetchDownloads(): Promise<DownloadsData> {
  return apiFetch<DownloadsData>('/api/downloads')
}

/** 加一条下载。同一个种子已经在下（或下完、文件还在）时返回那一条 */
export function addDownload(locator: { magnet: string } | { torrentUrl: string }, title: string): Promise<DownloadTask> {
  return requestJson<{ download: DownloadTask }>('/api/downloads', 'POST', { ...locator, title }).then(data => data.download)
}

/** 删掉一条下载：没下完的停下并删掉暂存数据；下完的只删记录，文件留在媒体库里 */
export function removeDownload(id: string): Promise<void> {
  return requestJson<Record<string, never>>(`/api/downloads/${encodeURIComponent(id)}`, 'DELETE').then(() => undefined)
}

function downloadIdSegment(id: string): string {
  const clean = id.trim()
  if (!clean || clean === '.' || clean === '..') {
    throw new Error('无效的下载任务 ID')
  }
  return encodeURIComponent(clean)
}

export function fetchDownloadFiles(id: string): Promise<DownloadFilesData> {
  return apiFetch<DownloadFilesData>(`/api/downloads/${downloadIdSegment(id)}/files`)
}

export function pauseDownload(id: string): Promise<DownloadTask> {
  return requestJson<{ download: DownloadTask }>(`/api/downloads/${downloadIdSegment(id)}/pause`, 'POST').then(data => data.download)
}

export function resumeDownload(id: string): Promise<DownloadTask> {
  return requestJson<{ download: DownloadTask }>(`/api/downloads/${downloadIdSegment(id)}/resume`, 'POST').then(data => data.download)
}

export function stopDownloadSeeding(id: string): Promise<DownloadTask> {
  return requestJson<{ download: DownloadTask }>(`/api/downloads/${downloadIdSegment(id)}/stop-seeding`, 'POST').then(data => data.download)
}

export function updateDownloadSelection(id: string, selectionRev: number, onlyFiles: number[]): Promise<DownloadTask> {
  return requestJson<{ download: DownloadTask }>(`/api/downloads/${downloadIdSegment(id)}/selection`, 'PUT', {
    selectionRev,
    onlyFiles,
  }).then(data => data.download)
}

// ---------- 目录 · 收藏 · 放送（M6） ----------
/**
 * 目录数据的来历：只在不是刚从上游取回时出现（来自上次运行留在盘上的一份、超过缓存时限、或上游连不上），
 * 界面据此显示「离线 · 更新于 …」。fetchedAt 是 RFC 3339；stale = 后台正在刷新，稍后重新请求可拿到新的；
 * offline = 最近一次刷新失败，仍在显示上一份。
 */
export interface CatalogFreshness { fetchedAt: string; stale: boolean; offline: boolean }
/** API 数据通过 lib/media.ts 适配，组件继续持有自己的契约。 */
export interface SummaryMediaData {
  anilistId: number; bgmId?: number; title: string; titleNative?: string; titleRomaji?: string; titleEnglish?: string
  cover?: string; banner?: string; hue?: number | null; trailerId?: string; year?: number; season?: string
  episodes: number | null; score?: number; bangumiScore?: number; popularity?: number; favourites?: number; sequel?: boolean; rank?: number; genres: string[]; description?: string
  status?: string; format?: string; duration?: number; source?: string; startDate?: string; studios?: string[]
  nextAiring?: { episode: number; at: number }; recentAiring?: { episode: number; at: number }
  relations?: { type: string; media: SummaryMediaData }[]; recommendations?: SummaryMediaData[]
  characters?: { name: string; image: string; role: string; actor?: string; actorImage?: string }[]
  episodeTitles?: { episode: number; title: string }[]
  /** 只在作品详情（GET /api/anime/{id}）的顶层出现 */
  freshness?: CatalogFreshness
  /** 封面的海报色阶；null / 缺省 = 用中性色 */
  posterTones?: PosterTones | null
}
/** 发现页一张卡片用到的字段（GET /api/discover 与 /api/discover/gems） */
export interface HomeMediaData {
  anilistId: number; title: string; titleNative?: string
  /** 不显示，只给磁力搜索（不少字幕组只用罗马音登记发布） */
  titleRomaji?: string; titleEnglish?: string
  cover?: string; banner?: string
  /** 目录给的封面主色换算出的 OKLCH 色相角；null = 没有可信色相，界面用中性色 */
  hue: number | null
  /** AniList 评分 0–100 */
  score?: number
  /** Bangumi 评分 0–10（未取整） */
  bangumiScore?: number
  episodes: number | null
  season?: SeasonName; year?: number; status?: string; format?: string; genres: string[]; description?: string
}
/** 热门榜的一项：名次与追番人数 */
export interface RankedMediaData extends HomeMediaData { rank: number; watchers: number }
/** 一次放送（Unix 秒）：今日更新的卡片，也是「下一集什么时候播」的来源 */
export interface HomeAiringData { scheduleId: number; anilistId: number; episode: number; airingAt: number; title: string; cover?: string; hue: number | null }
/** 发现页的一个板块；读取失败时 items 为空、error 写明原因 */
export interface HomeSectionData<T> { items: T[]; error?: string }
export interface DiscoverData {
  season: SeasonName; year: number
  /** 本季全部，按 AniList 评分从高到低；seasonTotal 是这一季一共几部（与 seasonal.items 同数） */
  seasonal: HomeSectionData<HomeMediaData>; seasonTotal: number
  trending: HomeSectionData<RankedMediaData>
  gems: HomeSectionData<HomeMediaData>
  /** 本年度（year）按 AniList 评分的前十 */
  yearly: HomeSectionData<HomeMediaData>
  /** 近七日的放送，按时间先后 */
  schedule: HomeSectionData<HomeAiringData>
  fetchedAt: number; freshness?: CatalogFreshness
}
/** GET /api/discover/gems 的 data 载荷：完结佳作的下一批（上游每次随机挑） */
export interface GemsData { items: HomeMediaData[] }
export type CollectionStatus = 'watching' | 'plan_to_watch' | 'completed' | 'dropped'
export interface CollectionEntry { anilistId: number; status: CollectionStatus; currentEpisode: number; score: number | null; media: SummaryMediaData; lastWatchedAt?: number }
export interface CollectionData { loggedIn: boolean; entries: CollectionEntry[] }
export interface CollectionEdit { status: CollectionStatus; progress: number; score: number | null }
export interface ScheduleAiring {
  scheduleId?: number
  anilistId: number
  episode: number
  airingAt: number
  title: string
  cover?: string
  hue?: number | null
  score?: number
  genres?: string[]
  episodes?: number | null
  posterTones?: PosterTones | null
  format?: string
  inLibrary: boolean
}
export interface ScheduleData { airings: ScheduleAiring[]; fetchedAt: number; freshness?: CatalogFreshness }
export const fetchDiscoverData = (signal?: AbortSignal) => apiFetch<DiscoverData>('/api/discover', { signal })
/** 完结佳作「换一批」：每次都向上游要新的一批，不走缓存 */
export const fetchMoreGems = (signal?: AbortSignal) => apiFetch<GemsData>('/api/discover/gems', { signal })
export type SeasonName = 'WINTER' | 'SPRING' | 'SUMMER' | 'FALL'
export interface SeasonalData { season: SeasonName; year: number; items: SummaryMediaData[]; fetchedAt: number; freshness?: CatalogFreshness }
/** 某一季的全部作品（animego 一页 200 条），后端十分钟缓存 */
export const fetchSeasonalData = (season: SeasonName, year: number, signal?: AbortSignal) =>
  apiFetch<SeasonalData>(`/api/seasonal?season=${season}&year=${year}`, { signal })
export interface TopYearCount { year: number; count: number }
export interface TopYearsData { years: TopYearCount[]; fetchedAt: number; freshness?: CatalogFreshness }
export interface TopData { year?: number; format?: string; season?: string; genre?: string; items: SummaryMediaData[]; fetchedAt: number; freshness?: CatalogFreshness }
export interface TopParams { year?: number; format?: string; season?: SeasonName; genre?: string }
export function fetchTopData(params: TopParams = {}, signal?: AbortSignal): Promise<TopData> {
  const qs = new URLSearchParams()
  if (params.year) qs.set('year', String(params.year))
  if (params.format) qs.set('format', params.format)
  if (params.season && params.year) qs.set('season', params.season)
  if (params.genre) qs.set('genre', params.genre)
  const suffix = qs.toString()
  return apiFetch<TopData>(suffix ? `/api/top?${suffix}` : '/api/top', { signal })
}
export const fetchTopYears = (signal?: AbortSignal) => apiFetch<TopYearsData>('/api/top/years', { signal })
export const fetchMediaData = (id: number, signal?: AbortSignal) => apiFetch<SummaryMediaData>(`/api/anime/${id}`, { signal })
/** GET /api/catalog/search 的 data 载荷：后端已把关键词收拢空白（query 是实际搜的词） */
export interface CatalogSearchData { query: string; items: SummaryMediaData[] }
/**
 * 按作品名搜目录。上游 animego 的这个端点不在限速豁免区（约每秒一次）且会打到 AniList：
 * 只在用户提交时调，后端缓存十分钟并做节流。
 */
export const fetchCatalogSearchData = (q: string, signal?: AbortSignal) =>
  apiFetch<CatalogSearchData>(`/api/catalog/search?q=${encodeURIComponent(q)}`, { signal })
export const fetchCollection = () => apiFetch<CollectionData>('/api/lists')
export const saveCollection = (id: number, data: CollectionEdit) => apiFetch<CollectionEntry>(`/api/lists/${id}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ status: data.status, currentEpisode: data.progress, score: data.score }) })
/** DELETE /api/lists/{id} 的 data 载荷 */
export interface CollectionDeleteData { deleted: boolean }
export const deleteCollection = (id: number) => apiFetch<CollectionDeleteData>(`/api/lists/${id}`, { method: 'DELETE' })
export const fetchSchedule = (signal?: AbortSignal) => apiFetch<ScheduleData>('/api/schedule', { signal })
