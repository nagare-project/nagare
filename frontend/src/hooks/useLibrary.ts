import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiAuthError } from '../lib/api'
import {
  addLibraryFolder,
  fetchLibrary,
  removeLibraryFolder,
  rescanLibrary,
} from '../lib/endpoints'
import type { AddFolderData, LibraryData, ScanStats } from '../lib/endpoints'
import { errorText } from '../lib/format'

/** 媒体库加载状态机 */
export type LibraryState =
  | { phase: 'loading' }
  | { phase: 'unauthorized' }
  | { phase: 'error'; message: string }
  | { phase: 'ready'; data: LibraryData }

export interface UseLibraryResult {
  state: LibraryState
  /** 重新拉取列表；已 ready 时保留旧数据直到新数据到达（不闪 loading） */
  reload: () => Promise<void>
  /** 添加文件夹并刷新列表；失败原样抛出（信封中文错误），由表单就地展示 */
  addFolder: (path: string) => Promise<AddFolderData>
  /** 删除文件夹并刷新列表；失败原样抛出 */
  removeFolder: (id: string) => Promise<void>
  /** 触发全量重扫并刷新列表，返回扫描统计；失败原样抛出 */
  rescan: () => Promise<ScanStats>
}

/** 后台识别作品期间多久刷新一次（封面一张张出来；识别本身按 animego 限速一秒一个） */
export const IDENTIFY_POLL_MS = 3000
/** 刚写入的文件还在静默等待期时多久刷新一次，等后端到点自动开始识别 */
export const IDENTIFY_WAITING_POLL_MS = 10_000
/** 识别因为 animego 不可用暂停时多久刷新一次：后端到点会自己重试，页面要能看到它恢复 */
export const IDENTIFY_PAUSED_POLL_MS = 30_000

/** 自动重扫的最小间隔（60 秒），避免频繁切回窗口或聚焦时反复扫盘 */
export const AUTO_RESCAN_MIN_INTERVAL_MS = 60_000
/** 页面保持可见时的周期性补扫间隔（120 秒），捕捉长开页面期间外部下载写入的文件 */
export const AUTO_RESCAN_PERIODIC_MS = 120_000

// 放在模块级而非 hook 实例内：切去其他路由再回到媒体库页会重新挂载，
// 若按实例记，慢 NAS 重扫尚未返回或失败（scannedAt 未前进）时切回来会并发/反复触发重扫
let lastScanAt = 0
let inFlightCount = 0

/** 测试用：清掉模块级的自动重扫节流与在途计数 */
export function resetAutoRescanForTest(): void {
  lastScanAt = 0
  inFlightCount = 0
}

export interface UseLibraryOptions {
  /**
   * 后台识别作品期间定时刷新（只给显示识别进度的媒体库页用）。其余页面不轮询：
   * 它们不显示进度，每三秒拉一整份媒体库是白费；而且刷新失败不能把页面内容换成错误页。
   */
  watchIdentify?: boolean
  /**
   * 仅在媒体库页开启：标签页可见时按节流自动触发后台重扫，捕捉外部 BT 下载的新增文件。
   * 不可见时不扫不轮询，避免唤醒休眠磁盘或 NAS。
   */
  autoRescan?: boolean
}

/**
 * 媒体库数据 hook：GET /api/library 的状态机 + 三个变更动作。
 * 变更动作成功后自动 reload，让列表始终反映后端最新扫描结果；
 * 动作的失败不进状态机（页面主体还好好的），抛给调用方就地提示。
 */
export function useLibrary({ watchIdentify = false, autoRescan = false }: UseLibraryOptions = {}): UseLibraryResult {
  const [state, setState] = useState<LibraryState>({ phase: 'loading' })
  // 请求序号：只采用最新一次请求的结果。慢的旧响应晚到时会把新数据盖回去
  //（比如盖掉「正在识别」，轮询就此停下；或盖掉刚改完的作品关联）
  const latest = useRef(0)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  /**
   * background：后台定时刷新。失败时保留已经显示的内容（只记日志）——
   * 一次刷新失败（自更新重启、偶发 5xx）不该把页面换成错误页、打断正在浏览器里播的视频。
   */
  const load = useCallback(async (background: boolean) => {
    const seq = ++latest.current
    try {
      const data = await fetchLibrary()
      if (seq !== latest.current || !mountedRef.current) return
      if (data.scannedAt !== null) {
        lastScanAt = Math.max(lastScanAt, data.scannedAt)
      }
      setState({ phase: 'ready', data })
    } catch (err) {
      if (seq !== latest.current || !mountedRef.current) return
      if (err instanceof ApiAuthError) {
        setState({ phase: 'unauthorized' })
        return
      }
      console.error('读取媒体库失败', err)
      const message = errorText(err, '读取媒体库失败')
      setState((prev) => (background && prev.phase === 'ready' ? prev : { phase: 'error', message }))
    }
  }, [])
  const reload = useCallback(() => load(false), [load])

  useEffect(() => {
    void reload()
  }, [reload])

  // 扫描之后后台在识别作品：期间定时刷新，识别完的那一次响应里不再带 identify，轮询自然停下；
  // 刚写入的文件处于静默等待期时放慢到 10 秒轮询；animego 不可用暂停时再放慢到 30 秒。标签页不可见时不刷新，切回来立刻补一次
  const identify = state.phase === 'ready' ? state.data.identify : undefined
  const pollMs = !watchIdentify
    ? 0
    : identify?.running
      ? IDENTIFY_POLL_MS
      : identify?.waiting
        ? IDENTIFY_WAITING_POLL_MS
        : identify?.error
          ? IDENTIFY_PAUSED_POLL_MS
          : 0
  useEffect(() => {
    if (pollMs === 0) return
    let timer: number | undefined
    const schedule = () => {
      window.clearTimeout(timer)
      if (document.visibilityState !== 'hidden') timer = window.setTimeout(() => void load(true), pollMs)
    }
    const onVisible = () => {
      if (document.visibilityState === 'visible') void load(true)
      else window.clearTimeout(timer)
    }
    schedule()
    document.addEventListener('visibilitychange', onVisible)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', onVisible)
    }
  }, [pollMs, state, load])

  const runAutoRescan = useCallback(async () => {
    if (inFlightCount > 0) return
    if (document.visibilityState !== 'visible') return
    if (Date.now() - lastScanAt < AUTO_RESCAN_MIN_INTERVAL_MS) return

    inFlightCount += 1
    // 尝试发起时即推进时间戳，避免同帧的 visibilitychange + focus 或失败/切页后反复扫盘
    lastScanAt = Date.now()
    try {
      await rescanLibrary()
      lastScanAt = Math.max(lastScanAt, Date.now())
      if (!mountedRef.current) return
      await load(true)
    } catch (err) {
      if (err instanceof ApiAuthError) {
        if (mountedRef.current) setState({ phase: 'unauthorized' })
        return
      }
      console.error('自动重新扫描失败', err)
    } finally {
      inFlightCount -= 1
    }
  }, [load])

  // 仅在媒体库页且已有文件夹时启用：可见状态下按 120s 周期补扫，切回标签页/窗口聚焦时按 60s 节流触发；
  // 隐藏标签页或卸载后立即取消定时器，绝不唤醒休眠磁盘
  const canAutoRescan = autoRescan && state.phase === 'ready' && state.data.folders.length > 0
  useEffect(() => {
    if (!canAutoRescan) return
    let cancelled = false
    let timer: number | undefined

    const clearTimer = () => {
      if (timer !== undefined) {
        window.clearTimeout(timer)
        timer = undefined
      }
    }

    const schedulePeriodic = () => {
      clearTimer()
      if (cancelled || document.visibilityState !== 'visible') return
      timer = window.setTimeout(() => {
        void triggerAndReschedule()
      }, AUTO_RESCAN_PERIODIC_MS)
    }

    const triggerAndReschedule = async () => {
      clearTimer()
      await runAutoRescan()
      if (!cancelled && document.visibilityState === 'visible') {
        schedulePeriodic()
      }
    }

    if (document.visibilityState === 'visible') {
      if (Date.now() - lastScanAt >= AUTO_RESCAN_MIN_INTERVAL_MS) {
        void triggerAndReschedule()
      } else {
        schedulePeriodic()
      }
    }

    const onVisibilityChange = () => {
      if (document.visibilityState === 'visible') {
        if (Date.now() - lastScanAt >= AUTO_RESCAN_MIN_INTERVAL_MS) {
          void triggerAndReschedule()
        } else {
          schedulePeriodic()
        }
      } else {
        clearTimer()
      }
    }

    const onFocus = () => {
      if (document.visibilityState !== 'visible') return
      if (Date.now() - lastScanAt >= AUTO_RESCAN_MIN_INTERVAL_MS) {
        void triggerAndReschedule()
      }
    }

    document.addEventListener('visibilitychange', onVisibilityChange)
    window.addEventListener('focus', onFocus)
    return () => {
      cancelled = true
      clearTimer()
      document.removeEventListener('visibilitychange', onVisibilityChange)
      window.removeEventListener('focus', onFocus)
    }
  }, [canAutoRescan, runAutoRescan])

  const addFolder = useCallback(
    async (path: string) => {
      inFlightCount += 1
      try {
        const result = await addLibraryFolder(path)
        lastScanAt = Math.max(lastScanAt, Date.now())
        await reload()
        return result
      } finally {
        inFlightCount -= 1
      }
    },
    [reload],
  )

  const removeFolder = useCallback(
    async (id: string) => {
      inFlightCount += 1
      try {
        await removeLibraryFolder(id)
        lastScanAt = Math.max(lastScanAt, Date.now())
        await reload()
      } finally {
        inFlightCount -= 1
      }
    },
    [reload],
  )

  const rescan = useCallback(async () => {
    inFlightCount += 1
    try {
      const { stats } = await rescanLibrary()
      lastScanAt = Math.max(lastScanAt, Date.now())
      await reload()
      return stats
    } finally {
      inFlightCount -= 1
    }
  }, [reload])

  return { state, reload, addFolder, removeFolder, rescan }
}
