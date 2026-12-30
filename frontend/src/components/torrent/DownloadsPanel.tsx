import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { ApiError } from '../../lib/api'
import { inFlight } from '../../lib/busy'
import {
  fetchDownloadFiles,
  fetchDownloads,
  fetchLibrary,
  fetchSettings,
  pauseDownload,
  pickDir,
  removeDownload,
  resumeDownload,
  stopDownloadSeeding,
  updateDownloadSelection,
  updateTorrentConfig,
} from '../../lib/endpoints'
import type { DownloadFileItem, DownloadsData, DownloadState, DownloadTask, LibraryCluster } from '../../lib/endpoints'
import { handOffFocus } from '../../lib/focus'
import { errorText, formatBytes, formatClock, formatRate } from '../../lib/format'
import { mono } from '../../theme'
import { RouteLink } from '../catalog/RouteLink'
import { FolderBrowser } from '../library/FolderBrowser'
import { Icon } from '../ui/Icon'
import type { IconName } from '../ui/Icon'
import { useDownloadsOptional } from './DownloadsContext'
import '../../styles/panels.css'
import './downloads.css'

/** 独立挂载（无 DownloadsProvider）时的轮询间隔：进行中 2 秒，空闲 15 秒 */
const ACTIVE_POLL_MS = 2000
const IDLE_POLL_MS = 15000

type FilterTab = 'all' | 'active' | 'done'

export interface DownloadsPanelProps {
  /** 由 TorrentsPage 传入的边下边播状态区；独立挂载时可省略 */
  streamingBanner?: ReactNode
}

function isTaskActive(task: DownloadTask): boolean {
  if (task.phase !== undefined) {
    return task.phase !== 'paused' && task.phase !== 'done' && task.phase !== 'failed'
  }
  return task.state === 'metadata' || task.state === 'downloading'
}

function shouldPollFast(task: DownloadTask): boolean {
  return isTaskActive(task) || task.seeding === true
}

function errorCodeLabel(code: string): string {
  switch (code) {
    case 'ERR_DISK_FULL':
      return '磁盘空间不足，清理空间后可手动继续'
    case 'ERR_NO_PEERS':
      return '长时间未连接到可用节点，建议更换其他资源'
    case 'ERR_TRACKER_UNREACHABLE':
      return 'Tracker 连接失败，可稍后重试'
    case 'ERR_TARGET_CONFLICT':
      return '目标位置已存在同名文件，未覆盖；处理冲突后可重试入库'
    case 'ERR_RECOVERY_REQUIRED':
      return '文件不完整或缺失，请修复或重新下载'
    case 'ERR_OWNERSHIP_CONFLICT':
      return '任务与旧版记录冲突，已隔离保护'
    case 'ERR_FORGET_PENDING':
      return '等待引擎释放任务句柄，请重试入库'
    case 'ERR_SCAN_PENDING':
      return '文件已发布，等待媒体库重新扫描确认'
    case 'ERR_ENGINE_ERROR':
      return '下载引擎遇到异常，请重试或重新添加'
    case 'ERR_SOURCE_CORRUPT':
      return '任务源数据已损坏，请删除后重新添加'
    default:
      return code
  }
}

/** 剩余下载时间格式化（纯函数，无效输入返回空串） */
function formatEta(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return ''
  const s = Math.ceil(seconds)
  if (s < 60) return `剩余 ${s} 秒`
  const m = Math.floor(s / 60)
  if (m < 60) return `剩余 ${m} 分钟`
  const h = Math.floor(m / 60)
  const remM = m % 60
  if (h < 24) return remM > 0 ? `剩余 ${h} 小时 ${remM} 分` : `剩余 ${h} 小时`
  const d = Math.floor(h / 24)
  return `剩余 ${d} 天`
}

function baseName(path: string): string {
  const parts = path.split(/[/\\]/)
  return (parts[parts.length - 1] ?? '').trim().toLowerCase()
}

function normalizeTitle(raw: string): string {
  return raw
    .replace(/(?:\[[^\]]*\]|【[^】]*】|\([^)]*\)|（[^）]*）)/g, ' ')
    .replace(/[\s._-]+/g, ' ')
    .trim()
    .toLowerCase()
}

/** 将下载任务与媒体库作品簇软匹配以取出封面图；匹配不到时回退到状态图标块 */
function matchClusterCover(task: DownloadTask, clusters: LibraryCluster[]): string | undefined {
  const withCover = clusters.filter((c): c is LibraryCluster & { cover: string } => Boolean(c.cover))
  if (withCover.length === 0) return undefined

  if (task.paths && task.paths.length > 0) {
    const targetNames = new Set(task.paths.map(baseName).filter(Boolean))
    if (targetNames.size > 0) {
      for (const cluster of withCover) {
        for (const group of cluster.groups) {
          if (group.items.some((item) => targetNames.has(baseName(item.fileName)))) {
            return cluster.cover
          }
        }
      }
    }
  }

  const taskCandidates = [task.name, task.title]
    .filter((s): s is string => typeof s === 'string' && s.trim() !== '')
    .map(normalizeTitle)
    .filter((s) => s.length >= 2)
  if (taskCandidates.length === 0) return undefined

  for (const cluster of withCover) {
    const clusterNames = [cluster.association?.title, cluster.matched?.title, cluster.title]
      .filter((s): s is string => typeof s === 'string' && s.trim() !== '')
      .map(normalizeTitle)
      .filter((s) => s.length >= 2)
    for (const cn of clusterNames) {
      if (taskCandidates.some((tn) => tn === cn || tn.includes(cn) || cn.includes(tn))) {
        return cluster.cover
      }
    }
  }
  return undefined
}

function tileIcon(state: DownloadState): IconName {
  switch (state) {
    case 'downloading':
      return 'download'
    case 'metadata':
      return 'broadcast'
    case 'done':
      return 'check'
    case 'failed':
      return 'alert'
  }
}

/**
 * 磁力下载页主体：页头（标题、可更改下载目录胶囊、搜索磁力入口）、筛选工具栏与紧凑任务列表。
 * 在 DownloadsProvider 内复用全局轮询与新完成状态，独立挂载（单元测试）时退回本地轮询。
 */
export function DownloadsPanel({ streamingBanner }: DownloadsPanelProps = {}) {
  const ctx = useDownloadsOptional()

  const [localData, setLocalData] = useState<DownloadsData | null>(null)
  const [localError, setLocalError] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [busyId, setBusyId] = useState<string | null>(null)
  const [selectingTask, setSelectingTask] = useState<DownloadTask | null>(null)
  const [selectingRev, setSelectingRev] = useState<number>(0)
  const [selectingFiles, setSelectingFiles] = useState<DownloadFileItem[]>([])
  const [selectedSet, setSelectedSet] = useState<Set<number>>(new Set())
  const [loadingFiles, setLoadingFiles] = useState(false)
  const [selectionError, setSelectionError] = useState<string | null>(null)
  const selectingTaskIdRef = useRef<string | null>(null)
  const [clearingDone, setClearingDone] = useState(false)
  const [filter, setFilter] = useState<FilterTab>('all')
  const [browsingDir, setBrowsingDir] = useState(false)
  const [pickingDir, setPickingDir] = useState(false)
  const [savingDir, setSavingDir] = useState(false)
  const [clusters, setClusters] = useState<LibraryCluster[]>([])

  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const section = useRef<HTMLDivElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const dirBtnRef = useRef<HTMLButtonElement>(null)
  const pickingRef = useRef(false)
  const mountedRef = useRef(true)
  const returnDirFocus = useRef(false)
  const dirBrowserId = useId()
  // 移除的那一行连同按钮一起消失：焦点交给页头标题，不掉到 <body> 上
  const handOff = useRef(false)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  // 进入下载页即清零顶栏绿点未读数；停留期间有新任务完成也即时同步
  const markAllRead = ctx?.markAllRead
  const unreadDoneCount = ctx?.unreadDoneCount ?? 0
  useEffect(() => {
    markAllRead?.()
  }, [markAllRead, unreadDoneCount])

  useEffect(() => {
    if (busyId !== null || !handOff.current) return
    handOff.current = false
    handOffFocus(heading.current, section.current)
  }, [busyId])

  useEffect(() => {
    if (browsingDir || savingDir || !returnDirFocus.current) return
    returnDirFocus.current = false
    dirBtnRef.current?.focus()
  }, [browsingDir, savingDir])

  const loadLocal = useCallback(async (): Promise<DownloadsData | null> => {
    try {
      const next = await fetchDownloads()
      if (!mountedRef.current) return null
      setLocalData(next)
      setLocalError(null)
      return next
    } catch (err) {
      if (!mountedRef.current) return null
      setLocalError(errorText(err, '读取下载列表失败'))
      return null
    }
  }, [])

  // 独立挂载（无 DownloadsProvider）时走本地轮询
  useEffect(() => {
    if (ctx !== null) return
    let alive = true
    const tick = async () => {
      const next = await loadLocal()
      if (!alive) return
      const active = next?.downloads.some(shouldPollFast) ?? false
      timer.current = setTimeout(() => void tick(), active ? ACTIVE_POLL_MS : IDLE_POLL_MS)
    }
    void tick()
    return () => {
      alive = false
      if (timer.current !== null) clearTimeout(timer.current)
    }
  }, [ctx, loadLocal])

  const data = ctx !== null ? ctx.data : localData
  const error = actionError ?? (ctx !== null ? ctx.error : localError)
  const recentDone = ctx?.recentDone ?? []
  const downloads = data?.downloads ?? []

  // 有下载任务时软拉一次媒体库用于封面匹配；仅当任务集合或状态变化时刷新，不随 2 秒进度轮询重复发请求
  const libraryTriggerKey = useMemo(
    () => (downloads.length === 0 ? '' : downloads.map((t) => `${t.id}:${t.state}`).join(',')),
    [downloads],
  )

  useEffect(() => {
    if (libraryTriggerKey === '') return
    let alive = true
    void fetchLibrary()
      .then((lib) => {
        if (alive) setClusters(lib.clusters)
      })
      .catch(() => {
        // 封面是增强展示，独立测试或接口不可用时静默回退到状态图标块
      })
    return () => {
      alive = false
    }
  }, [libraryTriggerKey])

  const refresh = useCallback(async (): Promise<void> => {
    if (ctx !== null) {
      await ctx.refresh()
    } else {
      await loadLocal()
    }
  }, [ctx, loadLocal])

  function closeDirBrowser(): void {
    returnDirFocus.current = true
    setBrowsingDir(false)
  }

  async function saveDownloadDir(chosen: string): Promise<boolean> {
    setSavingDir(true)
    setActionError(null)
    try {
      const settings = await fetchSettings()
      const torrent = settings.torrent
      if (torrent === undefined) {
        setActionError('当前版本不支持修改下载目录')
        return false
      }
      await updateTorrentConfig({
        seeding: torrent.seeding,
        portForwarding: torrent.portForwarding,
        listenPort: torrent.listenPort,
        trackers: torrent.trackers,
        useDefaultTrackers: torrent.useDefaultTrackers,
        downloadDir: chosen,
      })
      await refresh()
      return true
    } catch (err) {
      if (mountedRef.current) {
        setActionError(errorText(err, '修改下载目录失败'))
      }
      return false
    } finally {
      if (mountedRef.current) setSavingDir(false)
    }
  }

  async function handleChangeDir(): Promise<void> {
    if (browsingDir) {
      closeDirBrowser()
      return
    }
    if (pickingRef.current || savingDir) return
    pickingRef.current = true
    setPickingDir(true)
    setActionError(null)
    try {
      const res = await pickDir({
        initialDir: data?.dir,
        prompt: '选择下载目录',
      })
      if (!mountedRef.current) return
      if (res.supported) {
        if (!res.cancelled && res.path) {
          await saveDownloadDir(res.path)
        }
        return
      }
      setBrowsingDir(true)
    } catch (err) {
      if (!mountedRef.current) return
      if (err instanceof ApiError && err.status === 409) {
        setActionError(errorText(err, '文件夹选择窗口已打开，请先完成或取消当前选择'))
        return
      }
      setBrowsingDir(true)
    } finally {
      pickingRef.current = false
      if (mountedRef.current) setPickingDir(false)
    }
  }

  async function handlePause(task: DownloadTask): Promise<void> {
    setBusyId(task.id)
    setActionError(null)
    try {
      await pauseDownload(task.id)
      await refresh()
    } catch (err) {
      if (mountedRef.current) setActionError(errorText(err, '暂停下载失败'))
    } finally {
      if (mountedRef.current) setBusyId(null)
    }
  }

  async function handleResume(task: DownloadTask): Promise<void> {
    setBusyId(task.id)
    setActionError(null)
    try {
      await resumeDownload(task.id)
      await refresh()
    } catch (err) {
      if (mountedRef.current) setActionError(errorText(err, '恢复下载失败'))
    } finally {
      if (mountedRef.current) setBusyId(null)
    }
  }

  async function openSelection(task: DownloadTask): Promise<void> {
    selectingTaskIdRef.current = task.id
    setSelectingTask(task)
    setSelectingRev(0)
    setSelectingFiles([])
    setSelectedSet(new Set())
    setSelectionError(null)
    setLoadingFiles(true)
    setActionError(null)
    try {
      const res = await fetchDownloadFiles(task.id)
      if (!mountedRef.current || selectingTaskIdRef.current !== task.id) return
      setSelectingRev(res.selectionRev)
      setSelectingFiles(res.files)
      setSelectedSet(new Set(res.files.filter((f) => f.selected).map((f) => f.fileIdx)))
    } catch (err) {
      if (mountedRef.current && selectingTaskIdRef.current === task.id) {
        setSelectionError(errorText(err, '读取文件列表失败'))
      }
    } finally {
      if (mountedRef.current && selectingTaskIdRef.current === task.id) {
        setLoadingFiles(false)
      }
    }
  }

  function closeSelection(): void {
    selectingTaskIdRef.current = null
    setSelectingTask(null)
    setSelectingFiles([])
    setSelectedSet(new Set())
    setSelectionError(null)
  }

  async function saveSelection(): Promise<void> {
    if (!selectingTask || loadingFiles || selectedSet.size === 0) return
    const targetId = selectingTask.id
    setBusyId(targetId)
    setSelectionError(null)
    setActionError(null)
    try {
      await updateDownloadSelection(targetId, selectingRev, Array.from(selectedSet).sort((a, b) => a - b))
      if (mountedRef.current && selectingTaskIdRef.current === targetId) closeSelection()
      await refresh()
    } catch (err) {
      if (mountedRef.current && selectingTaskIdRef.current === targetId) {
        setSelectionError(errorText(err, '更新选集失败'))
      }
    } finally {
      if (mountedRef.current) setBusyId(null)
    }
  }

  async function handleStopSeeding(task: DownloadTask): Promise<void> {
    setBusyId(task.id)
    setActionError(null)
    try {
      if (ctx !== null) {
        await ctx.stopSeeding(task.id)
      } else {
        await stopDownloadSeeding(task.id)
        await loadLocal()
      }
    } catch (err) {
      if (mountedRef.current) {
        setActionError(errorText(err, '停止做种失败'))
      }
    } finally {
      if (mountedRef.current) setBusyId(null)
    }
  }

  async function handleRemove(task: DownloadTask): Promise<void> {
    setBusyId(task.id)
    setActionError(null)
    try {
      if (ctx !== null) {
        await ctx.remove(task.id)
      } else {
        await removeDownload(task.id)
        await loadLocal()
      }
      handOff.current = true
    } catch (err) {
      if (mountedRef.current) {
        setActionError(errorText(err, '删除下载失败'))
      }
    } finally {
      if (mountedRef.current) setBusyId(null)
    }
  }

  async function handleClearCompleted(): Promise<void> {
    if (clearingDone) return
    setClearingDone(true)
    setActionError(null)
    try {
      if (ctx !== null) {
        await ctx.clearCompleted()
      } else {
        const doneTasks = downloads.filter((t) => t.state === 'done' && !t.seeding)
        const results = await Promise.allSettled(doneTasks.map((t) => removeDownload(t.id)))
        const failed = results.find((r): r is PromiseRejectedResult => r.status === 'rejected')
        await loadLocal()
        if (failed && mountedRef.current) {
          setActionError(errorText(failed.reason, '清理已完成下载失败'))
        }
      }
    } catch (err) {
      if (mountedRef.current) {
        setActionError(errorText(err, '清理已完成下载失败'))
      }
    } finally {
      if (mountedRef.current) setClearingDone(false)
    }
  }

  const recentDoneIds = useMemo(() => new Set(recentDone.map((item) => item.id)), [recentDone])
  const activeCount = useMemo(() => downloads.filter(isTaskActive).length, [downloads])
  const doneCount = useMemo(() => downloads.filter((t) => t.state === 'done').length, [downloads])
  const clearableDoneCount = useMemo(
    () => downloads.filter((t) => t.state === 'done' && !t.seeding).length,
    [downloads],
  )

  const visibleTasks = useMemo(() => {
    if (filter === 'active') return downloads.filter(isTaskActive)
    if (filter === 'done') return downloads.filter((t) => t.state === 'done')
    return downloads
  }, [downloads, filter])

  const dirBusy = pickingDir || savingDir

  const tabs: Array<{ key: FilterTab; label: string; count: number }> = [
    { key: 'all', label: '全部', count: downloads.length },
    { key: 'active', label: '下载中', count: activeCount },
    { key: 'done', label: '已完成', count: doneCount },
  ]

  return (
    <div ref={section} className="downloads-section">
      <header className="torrents-head">
        <div className="torrents-head-left">
          <h1 ref={heading} id="downloads-heading" className="catalog-title" tabIndex={-1}>
            磁力下载
          </h1>
          {data && (
            <div className="dir-chip">
              <Icon name="folder" size={14} />
              <span className="dir-chip-path" style={mono} title={data.dir}>
                <bdi>{data.dir}</bdi>
              </span>
              <button
                ref={dirBtnRef}
                type="button"
                className="dir-chip-btn"
                aria-expanded={browsingDir}
                aria-controls={browsingDir ? dirBrowserId : undefined}
                {...inFlight(dirBusy, () => void handleChangeDir())}
              >
                {savingDir ? '保存中…' : pickingDir ? '打开中…' : '更改'}
              </button>
            </div>
          )}
        </div>
        <div className="torrents-head-actions">
          <RouteLink to="/search" className="btn btn--sm">
            <Icon name="search" size={15} />
            搜索磁力
          </RouteLink>
        </div>
      </header>

      {browsingDir && (
        <FolderBrowser
          id={dirBrowserId}
          chooseLabel="选择这个文件夹"
          hint="先点进要保存下载文件的文件夹"
          onChoose={(chosen) => {
            void saveDownloadDir(chosen).then((ok) => {
              if (ok) closeDirBrowser()
            })
          }}
          onCancel={closeDirBrowser}
          busy={savingDir}
        />
      )}

      {streamingBanner}

      {error !== null && (
        <p className="result result--err" role="alert">
          {error}
        </p>
      )}

      {downloads.length > 0 && (
        <div className="downloads-toolbar">
          <div className="downloads-tabs" role="group" aria-label="筛选下载任务">
            {tabs.map((tab) => (
              <button
                key={tab.key}
                type="button"
                className={filter === tab.key ? 'downloads-tab downloads-tab--active' : 'downloads-tab'}
                aria-pressed={filter === tab.key}
                onClick={() => setFilter(tab.key)}
              >
                <span>{tab.label}</span>{' '}
                <span className="downloads-tab-count" style={mono}>
                  {tab.count}
                </span>
              </button>
            ))}
          </div>
          {clearableDoneCount > 0 && (
            <button
              type="button"
              className="btn btn--sm"
              {...inFlight(clearingDone, () => void handleClearCompleted())}
            >
              {clearingDone ? '清空中…' : '清空已完成记录'}
            </button>
          )}
        </div>
      )}

      {data !== null && downloads.length === 0 && (
        <div className="task-panel">
          <div className="task-empty">
            <p className="task-empty-title">还没有下载任务</p>
            <p className="task-empty-body">
              在作品页或磁力搜索里点「下载」，整部种子会保存到上方目录，完成后自动加入媒体库。
            </p>
          </div>
        </div>
      )}

      {downloads.length > 0 && (
        <div className="task-panel">
          {visibleTasks.length === 0 ? (
            <div className="task-empty">
              <p className="task-empty-body">
                {filter === 'active' ? '当前没有下载中的任务' : '还没有已完成的下载'}
              </p>
            </div>
          ) : (
            <ul className="task-list">
              {visibleTasks.map((task) => (
                <DownloadRow
                  key={task.id}
                  task={task}
                  cover={matchClusterCover(task, clusters)}
                  isRecentDone={recentDoneIds.has(task.id)}
                  busy={busyId === task.id}
                  onPause={() => void handlePause(task)}
                  onResume={() => void handleResume(task)}
                  onSelect={() => void openSelection(task)}
                  onStopSeeding={() => void handleStopSeeding(task)}
                  onRemove={() => void handleRemove(task)}
                />
              ))}
            </ul>
          )}
        </div>
      )}

      {selectingTask !== null && (
        <div
          className="task-panel"
          role="dialog"
          aria-modal="true"
          aria-label={`选择文件：${selectingTask.name ?? selectingTask.title}`}
          onKeyDown={(e) => {
            if (e.key === 'Escape') closeSelection()
          }}
        >
          <div className="task-empty">
            <p className="task-empty-title">选择要下载的文件</p>
            {selectionError !== null && (
              <p className="result result--err" role="alert">
                {selectionError}
              </p>
            )}
            {loadingFiles ? (
              <p className="task-empty-body">正在加载文件列表…</p>
            ) : (
              <ul>
                {selectingFiles.map((f) => (
                  <li key={f.fileIdx}>
                    <label>
                      <input
                        type="checkbox"
                        checked={selectedSet.has(f.fileIdx)}
                        onChange={(e) => {
                          setSelectedSet((prev) => {
                            const next = new Set(prev)
                            if (e.target.checked) next.add(f.fileIdx)
                            else next.delete(f.fileIdx)
                            return next
                          })
                        }}
                      />{' '}
                      <span>{f.name}</span>{' '}
                      <span style={mono}>({formatBytes(f.length)})</span>
                    </label>
                  </li>
                ))}
              </ul>
            )}
            <div className="torrents-head-actions">
              <button
                type="button"
                className="btn btn--sm"
                disabled={loadingFiles || selectedSet.size === 0 || busyId === selectingTask.id}
                onClick={() => void saveSelection()}
              >
                保存选集
              </button>
              <button type="button" className="btn btn--sm" onClick={closeSelection}>
                取消
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

function DownloadRow({
  task,
  cover,
  isRecentDone,
  busy,
  onPause,
  onResume,
  onSelect,
  onStopSeeding,
  onRemove,
}: {
  task: DownloadTask
  cover?: string
  isRecentDone: boolean
  busy: boolean
  onPause: () => void
  onResume: () => void
  onSelect: () => void
  onStopSeeding: () => void
  onRemove: () => void
}) {
  const [imgFailed, setImgFailed] = useState(false)
  useEffect(() => {
    setImgFailed(false)
  }, [cover])

  const active = isTaskActive(task)
  const isSeeding = task.seeding === true
  const isPaused = task.phase === 'paused'
  const isQueued = task.phase === 'queued'
  const isCommitting = task.phase === 'committing'
  const pct = task.size ? Math.min(100, Math.floor((task.bytesDone / task.size) * 100)) : 0
  const name = task.name ?? task.title
  const removeLabel = active
    ? '取消并删除已下载部分'
    : isSeeding
      ? '停止做种并从列表移除'
      : task.state === 'done'
        ? '从列表移除'
        : '删除'
  const uploadMeta = isSeeding
    ? [
        `↑ ${formatRate(task.upRate ?? 0)}`,
        `已上传 ${formatBytes(task.uploadedBytes ?? 0)}`,
        `节点 ${task.peers}`,
      ].join(' · ')
    : task.uploadedBytes && task.uploadedBytes > 0
      ? `已上传 ${formatBytes(task.uploadedBytes)}`
      : null
  const eta =
    !isPaused && !isQueued && !isCommitting && task.state === 'downloading' && task.downRate > 0 && task.size !== undefined && task.size > task.bytesDone
      ? formatEta((task.size - task.bytesDone) / task.downRate)
      : ''
  const firstPath = task.paths && task.paths.length > 0 ? task.paths[0] : undefined
  const showCover = cover !== undefined && !imgFailed

  return (
    <li className="task-row" data-state={task.state}>
      {showCover ? (
        <div className="task-thumb">
          <img
            className="task-thumb-img"
            src={cover}
            alt=""
            loading="lazy"
            onError={() => setImgFailed(true)}
          />
          <span className={`task-thumb-dot task-thumb-dot--${task.state}`} aria-hidden="true" />
        </div>
      ) : (
        <div className={`task-tile task-tile--${task.state}`} aria-hidden="true">
          <Icon name={tileIcon(task.state)} size={18} />
        </div>
      )}

      <div className="task-body">
        <div className="task-title-row">
          <strong className="task-name" title={task.title}>
            {name}
          </strong>
          {isSeeding && (
            <span className="task-pill task-pill--seeding">做种中</span>
          )}
          {task.state === 'done' && isRecentDone && (
            <span className="task-pill task-pill--recent">刚完成</span>
          )}
          {isPaused && (
            <span className="task-pill task-pill--warn">已暂停</span>
          )}
          {isQueued && !isPaused && !isCommitting && (
            <span className="task-pill task-pill--warn">排队中</span>
          )}
          {task.phase === 'checking' && !isPaused && !isCommitting && (
            <span className="task-pill task-pill--warn">校验中</span>
          )}
          {isCommitting && !task.errorCode && (
            <span className="task-pill task-pill--warn">校验入库中</span>
          )}
          {isCommitting && task.errorCode && (
            <span className="task-pill task-pill--err">入库受阻</span>
          )}
          {task.state === 'metadata' && !isPaused && (
            <span className="task-pill task-pill--warn">正在找分享者</span>
          )}
          {task.state === 'failed' && (
            <span className="task-pill task-pill--err">失败</span>
          )}
        </div>

        {(active || isPaused) && !isCommitting && (
          <div
            className="torrent-bar"
            role="progressbar"
            aria-label={`${name} 下载进度`}
            aria-valuenow={pct}
            aria-valuemin={0}
            aria-valuemax={100}
          >
            <span className="torrent-bar-fill" style={{ width: `${pct}%` }} />
          </div>
        )}

        {active && !isCommitting && !isQueued && (
          <p className="task-meta" style={mono}>
            {[
              task.size ? `${formatBytes(task.bytesDone)} / ${formatBytes(task.size)}` : null,
              task.state === 'downloading' ? formatRate(task.downRate) : null,
              eta || null,
              `分享者 ${task.peers}`,
            ]
              .filter(Boolean)
              .join(' · ')}
          </p>
        )}

        {isQueued && (
          <p className="task-meta" style={mono}>
            {[
              task.size ? `${formatBytes(task.bytesDone)} / ${formatBytes(task.size)}` : null,
              '等待其他任务完成后自动开始',
            ]
              .filter(Boolean)
              .join(' · ')}
          </p>
        )}

        {task.state === 'metadata' && task.peers === 0 && (
          <p className="task-hint">还没连上分享这个种子的人，老种子可能需要等待。</p>
        )}

        {task.state === 'done' && (
          <div className="task-meta" style={mono}>
            <span className="task-meta-fixed">
              {[
                task.size ? formatBytes(task.size) : null,
                task.completedAt !== undefined ? `完成于 ${formatClock(task.completedAt)}` : '已完成',
              ]
                .filter(Boolean)
                .join(' · ')}
            </span>
            {uploadMeta !== null && (
              <>
                <span className="task-meta-sep" aria-hidden="true">·</span>
                <span className="task-meta-fixed">{uploadMeta}</span>
              </>
            )}
            {firstPath !== undefined && (
              <>
                <span className="task-meta-sep" aria-hidden="true">·</span>
                <span className="task-meta-path" title={task.paths!.join('\n')}>
                  <bdi>{firstPath}</bdi>
                  {task.paths!.length > 1 ? ` 等 ${task.paths!.length} 个文件` : ''}
                </span>
              </>
            )}
          </div>
        )}

        {(task.state === 'failed' ||
          (task.errorCode !== undefined && task.errorCode !== '') ||
          (task.error !== undefined && task.error !== '' && task.state !== 'done')) && (
          <p className="task-error">
            {task.errorCode ? errorCodeLabel(task.errorCode) : (task.error ?? '下载失败')}
          </p>
        )}
      </div>

      <div className="task-right">
        {task.state === 'downloading' && !isPaused && !isCommitting && !isQueued && (
          <span className="task-pct" style={mono}>
            {pct}%
          </span>
        )}
        {task.canPause && (
          <button
            type="button"
            className="btn btn--sm"
            aria-label={`暂停下载：${name}`}
            {...inFlight(busy, onPause)}
          >
            暂停
          </button>
        )}
        {task.canResume && (
          <button
            type="button"
            className="btn btn--sm"
            aria-label={`${isCommitting ? '重试入库' : '恢复下载'}：${name}`}
            {...inFlight(busy, onResume)}
          >
            {isCommitting ? '重试入库' : '继续'}
          </button>
        )}
        {task.canSelect && (
          <button
            type="button"
            className="btn btn--sm"
            aria-label={`选择文件：${name}`}
            {...inFlight(busy, onSelect)}
          >
            选集
          </button>
        )}
        {task.canStopSeeding && (
          <button
            type="button"
            className="btn btn--sm"
            aria-label={`停止做种：${name}`}
            {...inFlight(busy, onStopSeeding)}
          >
            停止做种
          </button>
        )}
        {task.state === 'done' && (
          <RouteLink to="/library" className="btn btn--sm">
            去媒体库
          </RouteLink>
        )}
        <button
          type="button"
          className="task-remove"
          aria-label={`${removeLabel}：${name}`}
          title={removeLabel}
          {...inFlight(busy, onRemove)}
        >
          <Icon name="close" size={16} />
        </button>
      </div>
    </li>
  )
}
