import { useEffect, useMemo, useRef, useState } from 'react'
import { Link } from '@tanstack/react-router'
import { ContinueSection } from '../components/library/ContinueSection'
import { LibraryCollection } from '../components/library/LibraryCollection'
import { QuickPlaySheet } from '../components/library/QuickPlaySheet'
import { Icon } from '../components/ui/Icon'
import { AddFolderForm } from '../components/library/AddFolderForm'
import { FolderErrors } from '../components/library/FolderErrors'
import { GettingStarted } from '../components/library/GettingStarted'
import { readSkipFolders, writeSkipFolders } from '../components/library/onboardingSkip'
import { NowPlayingBar } from '../components/library/NowPlayingBar'
import { ScanDrops } from '../components/library/ScanDrops'
import { SyncAlert } from '../components/library/SyncAlert'
import { useCollection } from '../components/media/CollectionContext'
import { useDownloadsOptional } from '../components/torrent/DownloadsContext'
import { UnauthorizedNotice } from '../components/UnauthorizedNotice'
import { useLibrary } from '../hooks/useLibrary'
import { usePlayerStatus } from '../hooks/usePlayerStatus'
import { useSettings } from '../hooks/useSettings'
import { pausePlayer, playFile, stopPlayer } from '../lib/endpoints'
import { describeSyncRetry, retryPendingSyncs } from '../lib/syncRetry'
import type { LibraryState } from '../hooks/useLibrary'
import type { Platform } from '../lib/endpoints'
import type { SettingsState } from '../hooks/useSettings'
import { inFlight } from '../lib/busy'
import { errorText, formatClock } from '../lib/format'
import { groupSeries, matchSeriesForDownload } from '../lib/librarySeries'
import { mono } from '../theme'
import '../components/library/library.css'
import '../components/library/library-page.css'

/** 顶栏状态行的一条消息；link 是附带的恢复动作（目前只有「去设置安装 mpv」） */
interface Notice {
  tone: 'dim' | 'ok' | 'err'
  text: string
  link?: { to: '/settings'; label: string }
}

/** mpv 缺失时的恢复动作：设置页有安装指引 + 一键复制 + 重新检测 */
const INSTALL_MPV_LINK = { to: '/settings', label: '去设置安装 mpv →' } as const

/**
 * `/library` 媒体库：顶栏（品牌 + mpv 状态 + 重扫 + 设置）、簇列表 /
 * 空态引导、底部正在播放条。token 获取仍走 main.tsx 的 acquireToken，
 * 这里只负责把 401 转成「走启动链接重新进入」的提示。
 */
export function LibraryPage() {
  // 只有媒体库页显示识别进度并启用可见态自动重扫：识别期间定时刷新，外部下载的新文件也会按节流自动出现
  const library = useLibrary({ watchIdentify: true, autoRescan: true })
  const settings = useSettings()
  const player = usePlayerStatus()
  const downloads = useDownloadsOptional()

  // 在媒体库页停留期间若有新的下载完成记录，立即刷新媒体库，让新作品第一时间排到首位
  const seenDoneIdsRef = useRef<Set<string>>(
    new Set((downloads?.recentDone ?? []).map((item) => item.id)),
  )
  const reloadLibrary = library.reload
  // 播放结束返回媒体库时立即刷新：让「继续观看」与刚落盘的单集进度当场更新（桌面窗口内切回网页层尤其需要）
  const wasPlayingRef = useRef(false)
  const playerStatus = player.status
  useEffect(() => {
    if (playerStatus === null) return
    if (wasPlayingRef.current && !playerStatus.playing) {
      void reloadLibrary()
    }
    wasPlayingRef.current = playerStatus.playing
  }, [playerStatus, reloadLibrary])

  useEffect(() => {
    const recent = downloads?.recentDone
    if (!recent) return
    let hasNew = false
    const nextIds = new Set<string>()
    for (const item of recent) {
      nextIds.add(item.id)
      if (!seenDoneIdsRef.current.has(item.id)) {
        hasNew = true
      }
    }
    seenDoneIdsRef.current = nextIds
    if (hasNew) {
      void reloadLibrary()
    }
  }, [downloads?.recentDone, reloadLibrary])

  const [notice, setNotice] = useState<Notice | null>(null)
  const [pendingFileId, setPendingFileId] = useState<string | null>(null)
  const [rescanBusy, setRescanBusy] = useState(false)
  const [playerBusy, setPlayerBusy] = useState(false)

  async function handlePlay(fileId: string): Promise<void> {
    if (pendingFileId !== null) return
    setPendingFileId(fileId)
    setNotice(null)
    try {
      const result = await playFile(fileId)
      // 乐观更新：先用 play 响应立起播放条（含弹幕状态），时长等 2s 后首拍轮询校正
      player.apply({
        playing: true,
        fileId,
        title: result.title,
        position: 0,
        duration: 0,
        paused: false,
        danmaku: result.danmaku,
      })
    } catch (err) {
      console.error('播放失败', err)
      // mpv 没装时播放必失败，错误旁直接给出去处，别让用户去猜
      const isMpvMissing = settings.state.phase === 'ready' && !settings.state.data.mpv.found
      setNotice({
        tone: 'err',
        text: errorText(err, '播放失败'),
        ...(isMpvMissing ? { link: INSTALL_MPV_LINK } : {}),
      })
    } finally {
      setPendingFileId(null)
    }
  }

  async function handleTogglePause(paused: boolean): Promise<void> {
    setPlayerBusy(true)
    try {
      await pausePlayer(paused)
      await player.refresh()
    } catch (err) {
      console.error('暂停/继续失败', err)
      setNotice({ tone: 'err', text: errorText(err, '暂停/继续失败') })
    } finally {
      setPlayerBusy(false)
    }
  }

  async function handleStop(): Promise<void> {
    setPlayerBusy(true)
    try {
      await stopPlayer()
      await player.refresh()
    } catch (err) {
      console.error('停止播放失败', err)
      setNotice({ tone: 'err', text: errorText(err, '停止播放失败') })
    } finally {
      setPlayerBusy(false)
    }
  }

  // 同步横幅上的「重试」：当场补发一轮，结果说在状态行上；横幅随后按最新状态刷新（补上了就消失）
  async function handleRetrySync(): Promise<void> {
    try {
      setNotice(describeSyncRetry(await retryPendingSyncs()))
    } catch (err) {
      console.error('补记看完失败', err)
      setNotice({ tone: 'err', text: errorText(err, '补记看完失败') })
    } finally {
      await player.refresh()
    }
  }

  async function handleRescan(): Promise<void> {
    setRescanBusy(true)
    setNotice({ tone: 'dim', text: '正在重新扫描 …' })
    try {
      const stats = await library.rescan()
      // 不报分组数：海报墙按作品归组之后，后端的分组数与海报数对不上，只会让人困惑
      setNotice({ tone: 'ok', text: `扫描完成 · ${stats.videos} 个视频` })
    } catch (err) {
      console.error('重新扫描失败', err)
      setNotice({ tone: 'err', text: errorText(err, '重新扫描失败') })
    } finally {
      setRescanBusy(false)
    }
  }

  if (library.state.phase === 'unauthorized' || settings.state.phase === 'unauthorized') {
    return <UnauthorizedNotice />
  }

  const playing = player.status?.playing === true ? player.status : null
  // 一个文件夹都没有时由引导屏接管：「重新扫描」无物可扫，mpv 缺失也已在引导卡里讲清
  const noFolders = library.state.phase === 'ready' && library.state.data.folders.length === 0
  const statusLine = pickStatusLine(notice, player.error, library.state)

  return (
    <main
      className={playing !== null ? 'lib-shell library-page lib-shell--with-bar' : 'lib-shell library-page'}
    >
      <header className="page-head">
        <h1 className="page-title">媒体库</h1>
        <MpvChip state={settings.state} />
        <span className="page-head-spacer" />
        <div className="page-head-actions">
          <Link to="/settings" hash="folders" className="btn btn--sm" aria-label="管理文件夹" title="管理文件夹"><Icon name="folder" size={16} />管理文件夹</Link>
          {!noFolders && (
            <button
              type="button"
              className="btn btn--sm"
              {...inFlight(rescanBusy || library.state.phase !== 'ready', () => void handleRescan())}
            >
              <Icon name="refresh" size={16} />{rescanBusy ? '扫描中 …' : '重新扫描'}
            </button>
          )}
        </div>
      </header>

      {!noFolders && <MpvAlert state={settings.state} />}
      <SyncAlert status={player.status} onRetry={handleRetrySync} />
      {library.state.phase === 'ready' && <FolderErrors folders={library.state.data.folders} />}

      <p
        className={statusLine === null ? 'result lib-status' : `result lib-status result--${statusLine.tone}`}
        style={mono}
        role="status"
        aria-live="polite"
      >
        {statusLine?.text}
        {statusLine?.link !== undefined && (
          <Link to={statusLine.link.to} hash="player" className="link lib-status-link">
            {statusLine.link.label}
          </Link>
        )}
      </p>

      <IdentifyLine state={library.state} />

      {/* 有内容时挂在这里；一部作品都没有时改由空态摊开（见 LibraryBody），
          否则同一条信息会在一屏里出现两次 */}
      {library.state.phase === 'ready' && library.state.data.clusters.length > 0 && (
        <ScanDrops folders={library.state.data.folders} />
      )}

      <LibraryBody
        state={library.state}
        settingsState={settings.state}
        onRetry={() => void library.reload()}
        onAdd={library.addFolder}
        onReloadSettings={settings.reload}
        onPlay={handlePlay}
        activeFileId={playing?.fileId ?? null}
        pendingFileId={pendingFileId}
      />

      {playing !== null && (
        <NowPlayingBar
          status={playing}
          busy={playerBusy}
          onTogglePause={(paused) => void handleTogglePause(paused)}
          onStop={() => void handleStop()}
        />
      )}
    </main>
  )
}

/**
 * 后台识别作品的进度。单独一行、不放进状态行的 live region：进度每几秒变一次，
 * 放进去读屏会一条条念；也不该被「扫描完成」这类一次性消息挤掉。
 */
function IdentifyLine({ state }: { state: LibraryState }) {
  const identify = state.phase === 'ready' ? state.data.identify : undefined
  if (identify === undefined) return null
  const text = identify.running
    ? identify.total > 0
      ? `正在识别作品 ${identify.done}/${identify.total}：认出来的会显示封面和作品名，同一部番的多个版本归到一起`
      : '正在识别作品…'
    : identify.waiting && !identify.error
      ? '检测到刚写入的文件，稍候自动识别作品…'
      : `作品识别暂停：${identify.error ?? ''}`
  return (
    <p className="result result--dim lib-status lib-identify" style={mono}>
      {text}
    </p>
  )
}

/**
 * mpv 状态点：找到 → 绿；找不到 → 红；其余（加载中/失败）→ 灰。
 * 点的颜色只是视觉：同一句状态以文字写在后面（读屏念得到，不只靠颜色），鼠标悬停时 title 也是它。
 */
function MpvChip({ state }: { state: SettingsState }) {
  const mpv = state.phase === 'ready' ? state.data.mpv : null
  const dotClass =
    mpv === null ? 'mpv-dot' : mpv.found ? 'mpv-dot mpv-dot--ok' : 'mpv-dot mpv-dot--missing'
  const status =
    mpv === null
      ? '状态未知'
      : mpv.embedded === true
        ? '已就绪 · 内置在 tomoru 的窗口里'
        : mpv.found
          ? `已就绪${mpv.version !== undefined ? ` · ${mpv.version}` : ''}`
          : '未找到'
  return (
    <span className="mpv-chip" title={`mpv ${status}`}>
      <span className={dotClass} aria-hidden="true" />
      mpv<span className="visually-hidden"> {status}</span>
    </span>
  )
}

/** mpv 缺失时的显眼提示条：一句 hint + 去设置页（安装指引 / 复制命令 / 重新检测都在那） */
function MpvAlert({ state }: { state: SettingsState }) {
  if (state.phase !== 'ready' || state.data.mpv.found) return null
  return (
    <p className="alert-warn" role="alert">
      未检测到 mpv，无法播放。{state.data.mpv.hint ?? '请先安装 mpv。'}{' '}
      <Link to={INSTALL_MPV_LINK.to} hash="player" className="link alert-warn-link">
        {INSTALL_MPV_LINK.label}
      </Link>
    </p>
  )
}

interface LibraryBodyProps {
  state: LibraryState
  /** 引导屏要据此显示 mpv 与账号的就绪状态 */
  settingsState: SettingsState
  onRetry: () => void
  onAdd: ReturnType<typeof useLibrary>['addFolder']
  /** 引导屏里重新检测 mpv 之后刷新设置 */
  onReloadSettings: () => Promise<void>
  onPlay: (fileId: string) => Promise<void>
  activeFileId: string | null
  pendingFileId: string | null
}

/**
 * 选了「先不添加本地文件夹」之后的首页：一张小卡片代替整屏欢迎页。
 * 想加的时候表单就在这里；想重看引导也有入口（跳过只是本机浏览器里的一个记号）。
 */
function EmptyLibrary({ onAdd, onShowGuide, platform }: { onAdd: LibraryBodyProps['onAdd']; onShowGuide: () => void; platform?: Platform }) {
  return (
    <section className="page-notice library-empty" aria-labelledby="library-empty-heading">
      <h2 id="library-empty-heading" className="page-notice-title">
        本地媒体库还是空的
      </h2>
      <p className="page-notice-copy">
        磁力看番不需要本地文件夹。想把硬盘里的番也交给 tomoru 整理，随时可以在这里添加。
      </p>
      <div className="library-empty-form">
        <AddFolderForm onAdd={onAdd} platform={platform} />
      </div>
      <p className="page-notice-actions">
        <Link to="/" className="btn btn--sm btn--primary">
          去发现页选番
        </Link>
        <button type="button" className="btn btn--sm" onClick={onShowGuide}>
          显示新手引导
        </button>
      </p>
    </section>
  )
}

/** 主体三态：loading / error / ready（ready 内再分空态、无视频、簇列表） */
function LibraryBody({
  state,
  settingsState,
  onRetry,
  onAdd,
  onReloadSettings,
  onPlay,
  activeFileId,
  pendingFileId,
}: LibraryBodyProps) {
  const [skipFolders, setSkipFolders] = useState(readSkipFolders)
  const [quickPlayKey, setQuickPlayKey] = useState<string | null>(null)
  const quickPlayOpener = useRef<HTMLElement | null>(null)
  const downloads = useDownloadsOptional()

  const series = useMemo(
    () => (state.phase === 'ready' ? groupSeries(state.data.clusters) : []),
    [state],
  )
  const seriesRef = useRef(series)
  seriesRef.current = series

  const freshKeys = useMemo(() => {
    const keys = new Set<string>()
    const recent = downloads?.recentDone
    if (!recent || recent.length === 0 || series.length === 0) return keys
    for (const notice of recent) {
      const matched = matchSeriesForDownload(notice, series)
      if (matched) keys.add(matched.key)
    }
    return keys
  }, [downloads?.recentDone, series])

  const registerLibraryPlay = downloads?.registerLibraryPlay
  useEffect(() => {
    if (!registerLibraryPlay) return
    registerLibraryPlay((notice) => {
      const current = seriesRef.current
      if (current.length === 0) return false
      const matched = matchSeriesForDownload(notice, current)
      const target = matched ?? [...current].sort((a, b) => b.latestMtimeMs - a.latestMtimeMs)[0]!
      quickPlayOpener.current = null
      setQuickPlayKey(target.key)
      return true
    })
    return () => registerLibraryPlay(null)
  }, [registerLibraryPlay])

  const collection = useCollection()

  const quickPlaySeries = useMemo(() => {
    if (quickPlayKey === null) return null
    return series.find((s) => s.key === quickPlayKey) ?? null
  }, [quickPlayKey, series])

  const continueItems = useMemo(() => {
    if (state.phase !== 'ready') return []
    const { clusters: list, continueWatching: raw } = state.data
    if (raw.length === 0 || collection.entries.length === 0) return raw
    const bannerByAnilistId = new Map<number, string>()
    for (const entry of collection.entries) {
      if (entry.media.banner) bannerByAnilistId.set(entry.anilistId, entry.media.banner)
    }
    if (bannerByAnilistId.size === 0) return raw
    const bannerByFileId = new Map<string, string>()
    for (const cluster of list) {
      const anilistId =
        cluster.association?.mode === 'manual'
          ? cluster.association.anilistId
          : cluster.association?.mode === 'none'
            ? undefined
            : cluster.matched?.anilistId
      if (!anilistId) continue
      const banner = bannerByAnilistId.get(anilistId)
      if (!banner) continue
      for (const group of cluster.groups) {
        for (const item of group.items) {
          bannerByFileId.set(item.fileId, banner)
        }
      }
    }
    return raw.map((item) => {
      if (item.banner) return item
      const banner = bannerByFileId.get(item.fileId)
      return banner ? { ...item, banner } : item
    })
  }, [state, collection.entries])

  function chooseSkip(skip: boolean): void {
    writeSkipFolders(skip)
    setSkipFolders(skip)
  }

  if (state.phase === 'loading') {
    return (
      <p className="result result--dim" style={mono}>
        正在读取媒体库 …
      </p>
    )
  }

  if (state.phase === 'error') {
    return (
      <div className="page-notice">
        <h2 className="page-notice-title">读取媒体库失败</h2>
        <p className="page-notice-copy result--err">{state.message}</p>
        <p className="page-notice-actions">
          <button type="button" className="btn btn--sm" onClick={onRetry}>
            重试
          </button>
        </p>
      </div>
    )
  }

  // 此处 state.phase 只剩 'ready'（unauthorized 已在页面层拦截）
  if (state.phase !== 'ready') return null
  const { folders, clusters } = state.data

  if (folders.length === 0) {
    // 设置还在读：不知道 mpv 装没装。选过跳过的人先别闪一整屏引导
    if (skipFolders && settingsState.phase === 'loading') return null
    // mpv 是必需项：没装好之前，跳过也照样显示引导
    const mpvFound = settingsState.phase === 'ready' && settingsState.data.mpv.found
    if (skipFolders && mpvFound) {
      return <EmptyLibrary onAdd={onAdd} onShowGuide={() => chooseSkip(false)} platform={settingsState.data.platform} />
    }
    // 首次运行：不把「添加文件夹」摆成唯一入口（磁力那条路不需要它）
    return (
      <GettingStarted
        settings={settingsState}
        onAdd={onAdd}
        onReloadSettings={onReloadSettings}
        onSkipFolders={mpvFound ? () => chooseSkip(true) : undefined}
      />
    )
  }

  if (clusters.length === 0) {
    // 一个都没扫到时，「为什么」就是这一页的全部内容 —— 所以默认展开。
    // 顶上那份此时不渲染（见页面里的 clusters.length > 0 判断）。
    const dropped = folders.reduce((n, f) => n + (f.dropped?.total ?? 0), 0)
    return (
      <div className="page-notice">
        <h2 className="page-notice-title">没有发现视频文件</h2>
        <p className="page-notice-copy">
          {dropped > 0
            ? `已添加 ${folders.length} 个文件夹，扫描到的 ${dropped} 项都被跳过了。`
            : `已添加 ${folders.length} 个文件夹，但里面没有扫描到视频。检查路径是否正确，或到「设置」里调整文件夹后重新扫描。`}
        </p>
        {dropped > 0 && (
          <div className="page-notice-detail">
            <ScanDrops folders={folders} open />
          </div>
        )}
      </div>
    )
  }

  return (
    <>
      <ContinueSection
        items={continueItems}
        onPlay={(fileId) => void onPlay(fileId)}
        activeFileId={activeFileId}
        pendingFileId={pendingFileId}
      />
      <LibraryCollection
        clusters={clusters}
        identifying={state.data.identify?.running === true}
        {...(freshKeys.size > 0 ? { freshKeys } : {})}
        onOpenQuickPlay={(targetSeries, opener) => {
          quickPlayOpener.current = opener
          setQuickPlayKey(targetSeries.key)
        }}
      />
      <QuickPlaySheet
        series={quickPlaySeries}
        opener={quickPlayOpener.current}
        activeFileId={activeFileId}
        pendingFileId={pendingFileId}
        onPlay={onPlay}
        onClose={() => setQuickPlayKey(null)}
      />
    </>
  )
}

/** 状态行优先级：主动消息（扫描/播放反馈）> 播放器轮询错误 > 上次扫描时间 */
function pickStatusLine(
  notice: Notice | null,
  playerError: string | null,
  libState: LibraryState,
): Notice | null {
  if (notice !== null) return notice
  if (playerError !== null) return { tone: 'err', text: playerError }
  if (libState.phase === 'ready' && libState.data.folders.length > 0 && libState.data.scannedAt !== null) {
    return { tone: 'dim', text: `上次扫描 ${formatClock(libState.data.scannedAt)}` }
  }
  return null
}
