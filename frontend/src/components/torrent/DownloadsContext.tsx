import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useRouter } from '@tanstack/react-router'
import { ApiAuthError } from '../../lib/api'
import { fetchDownloads, removeDownload, stopDownloadSeeding } from '../../lib/endpoints'
import type { DownloadsData, DownloadTask } from '../../lib/endpoints'
import { errorText } from '../../lib/format'

/** 有在下的任务时每 2 秒刷新一次；都停了就放慢到 15 秒 */
export const DOWNLOADS_ACTIVE_POLL_MS = 2000
export const DOWNLOADS_IDLE_POLL_MS = 15000

/** 记录用户已看过/确认过的最新完成时间戳（毫秒），避免刷新页面或首次打开时重复弹窗 */
export const SEEN_COMPLETED_AT_KEY = 'tomoru.downloads.seenCompletedAt'

export interface CompletedNotice {
  id: string
  title: string
  paths: string[]
  completedAt: number
}

export interface DownloadsContextValue {
  data: DownloadsData | null
  error: string | null
  hasActive: boolean
  unreadDoneCount: number
  /** 最近刚完成的任务列表（用于媒体库标「刚入库」、下载页标「刚完成」） */
  recentDone: CompletedNotice[]
  /** 底部全局提示当前展示的完成记录 */
  toast: CompletedNotice | null
  dismissToast: () => void
  markAllRead: () => void
  refresh: () => Promise<DownloadsData | null>
  remove: (id: string) => Promise<void>
  stopSeeding: (id: string) => Promise<void>
  clearCompleted: () => Promise<void>
  /** 媒体库页挂载时注册：在媒体库页点提示条「立即播放」时直接拉起快速播放弹窗，返回 true 表示已处理 */
  registerLibraryPlay: (fn: ((notice: CompletedNotice) => boolean) | null) => void
  /** 触发已注册的媒体库快速播放回调 */
  triggerLibraryPlay: (notice: CompletedNotice) => boolean
}

const DownloadsContext = createContext<DownloadsContextValue | null>(null)

function isTaskActive(task: DownloadTask): boolean {
  if (task.phase !== undefined) {
    return task.phase !== 'paused' && task.phase !== 'done' && task.phase !== 'failed'
  }
  return task.state === 'metadata' || task.state === 'downloading'
}

function shouldPollFast(task: DownloadTask): boolean {
  return isTaskActive(task) || task.seeding === true
}

function toCompletedNotice(task: DownloadTask): CompletedNotice {
  const name = task.name?.trim()
  return {
    id: task.id,
    title: name ? name : task.title,
    paths: task.paths ? [...task.paths] : [],
    completedAt: task.completedAt ?? Date.now(),
  }
}

function isPageVisible(): boolean {
  return typeof document === 'undefined' || document.visibilityState === 'visible'
}

/** localStorage 在隐私模式或无存储替身的测试环境可能不可用，失败按未记录处理 */
function readSeenCompletedAt(): number | null {
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.getItem !== 'function') return null
    const raw = window.localStorage.getItem(SEEN_COMPLETED_AT_KEY)
    if (raw === null || raw === '') return null
    const parsed = Number(raw)
    return Number.isFinite(parsed) && parsed >= 0 ? parsed : null
  } catch {
    return null
  }
}

function writeSeenCompletedAt(timestamp: number): void {
  if (!Number.isFinite(timestamp) || timestamp < 0) return
  try {
    if (typeof window === 'undefined' || typeof window.localStorage?.setItem !== 'function') return
    window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, String(timestamp))
  } catch {
    // 隐私模式或存储配额满时静默忽略，不影响当次会话内的提醒
  }
}

/**
 * 全局磁力下载状态与完成提醒：
 * - 挂在根布局，切页面不断开轮询；
 * - 仅在页面可见且鉴权有效时轮询（有活动任务 2 秒、空闲 15 秒，回到前台立即拉一次）；
 * - 识别新完成的任务，驱动顶栏绿点、底部完成提示条以及媒体库/下载页的「刚入库/刚完成」标记。
 */
export function DownloadsProvider({ children }: { children: ReactNode }) {
  const router = useRouter({ warn: false })
  const routerRef = useRef(router)
  routerRef.current = router

  const [data, setData] = useState<DownloadsData | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [unreadDoneCount, setUnreadDoneCount] = useState(0)
  const [recentDone, setRecentDone] = useState<CompletedNotice[]>([])
  const [toast, setToast] = useState<CompletedNotice | null>(null)

  const dataRef = useRef<DownloadsData | null>(null)
  const aliveRef = useRef(true)
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const requestSeqRef = useRef(0)
  const authStoppedRef = useRef(false)

  // 首次成功拉取后建立基线；knownDoneIds 记录本会话已见过的已完成任务 ID
  const initializedRef = useRef(false)
  const knownDoneIdsRef = useRef<Set<string>>(new Set())
  const seenCompletedAtRef = useRef<number | null>(readSeenCompletedAt())
  const maxDoneTimestampRef = useRef<number>(seenCompletedAtRef.current ?? 0)

  const libraryPlayRef = useRef<((notice: CompletedNotice) => boolean) | null>(null)

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current)
      timerRef.current = null
    }
  }, [])

  const persistSeenWatermark = useCallback((candidate?: number) => {
    const next = Math.max(
      seenCompletedAtRef.current ?? 0,
      maxDoneTimestampRef.current,
      candidate ?? 0,
    )
    if (next <= 0) return
    seenCompletedAtRef.current = next
    maxDoneTimestampRef.current = next
    writeSeenCompletedAt(next)
  }, [])

  const processDownloads = useCallback((next: DownloadsData) => {
    const doneTasks: DownloadTask[] = []
    for (const task of next.downloads) {
      if (isTaskActive(task)) {
        // 同一 infohash 被移除后重新下载，需要清出已知已完成集合，以便再次完成时提醒
        knownDoneIdsRef.current.delete(task.id)
      } else if (task.state === 'done') {
        doneTasks.push(task)
      }
    }

    const maxInBatch = doneTasks.reduce((max, task) => Math.max(max, task.completedAt ?? 0), 0)
    if (maxInBatch > maxDoneTimestampRef.current) {
      maxDoneTimestampRef.current = maxInBatch
    }

    let newlyDone: DownloadTask[] = []
    if (!initializedRef.current) {
      initializedRef.current = true
      const watermark = seenCompletedAtRef.current
      if (watermark === null) {
        // 全新浏览器首次加载：静默建立基线，不为历史已完成任务弹提示
        for (const task of doneTasks) knownDoneIdsRef.current.add(task.id)
        const seed = maxInBatch > 0 ? maxInBatch : Date.now()
        seenCompletedAtRef.current = seed
        maxDoneTimestampRef.current = Math.max(maxDoneTimestampRef.current, seed)
        writeSeenCompletedAt(seed)
        return
      }
      // 已有水位线：找出用户离开期间新完成的任务
      newlyDone = doneTasks.filter(
        (task) => !knownDoneIdsRef.current.has(task.id) && (task.completedAt ?? 0) > watermark,
      )
      for (const task of doneTasks) knownDoneIdsRef.current.add(task.id)
    } else {
      newlyDone = doneTasks.filter((task) => !knownDoneIdsRef.current.has(task.id))
      for (const task of doneTasks) knownDoneIdsRef.current.add(task.id)
    }

    if (newlyDone.length === 0) return

    const notices = newlyDone
      .map(toCompletedNotice)
      .sort((a, b) => b.completedAt - a.completedAt)

    const newest = notices[0]!
    if (newest.completedAt > maxDoneTimestampRef.current) {
      maxDoneTimestampRef.current = newest.completedAt
    }

    setRecentDone((prev) => {
      const seen = new Set<string>()
      const merged: CompletedNotice[] = []
      for (const item of [...notices, ...prev]) {
        if (seen.has(item.id)) continue
        seen.add(item.id)
        merged.push(item)
      }
      return merged
    })
    setToast(newest)

    const isOnTorrents = routerRef.current?.state.location.pathname === '/torrents'
    if (isOnTorrents) {
      persistSeenWatermark(newest.completedAt)
    } else {
      setUnreadDoneCount((prev) => prev + notices.length)
    }
  }, [persistSeenWatermark])

  const loadRef = useRef<() => Promise<DownloadsData | null>>(async () => null)

  const scheduleNext = useCallback((active: boolean) => {
    clearTimer()
    if (!aliveRef.current || authStoppedRef.current || !isPageVisible()) return
    timerRef.current = setTimeout(() => {
      void loadRef.current()
    }, active ? DOWNLOADS_ACTIVE_POLL_MS : DOWNLOADS_IDLE_POLL_MS)
  }, [clearTimer])

  const load = useCallback(async (): Promise<DownloadsData | null> => {
    clearTimer()
    const seq = ++requestSeqRef.current
    try {
      const next = await fetchDownloads()
      if (!aliveRef.current || seq !== requestSeqRef.current) return null
      if (!next || !Array.isArray(next.downloads)) {
        // 载荷缺少 downloads 数组（例如不关心下载接口的旧测试桩返回 `{}`）：静默忽略且不再空转
        return null
      }
      authStoppedRef.current = false
      dataRef.current = next
      setData(next)
      setError(null)
      processDownloads(next)
      scheduleNext(next.downloads.some(shouldPollFast))
      return next
    } catch (err) {
      if (!aliveRef.current || seq !== requestSeqRef.current) return null
      if (err instanceof ApiAuthError) {
        // 鉴权失败（401）：立即停轮询，不刷错误也不干扰未登录恢复页
        authStoppedRef.current = true
        clearTimer()
        return null
      }
      setError(errorText(err, '读取下载列表失败'))
      scheduleNext(false)
      return null
    }
  }, [clearTimer, processDownloads, scheduleNext])

  loadRef.current = load

  useEffect(() => {
    aliveRef.current = true
    if (isPageVisible()) {
      void load()
    }
    const onVisibilityChange = () => {
      if (!isPageVisible()) {
        clearTimer()
        return
      }
      if (!authStoppedRef.current) {
        void load()
      }
    }
    document.addEventListener('visibilitychange', onVisibilityChange)
    return () => {
      aliveRef.current = false
      clearTimer()
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
  }, [clearTimer, load])

  const dismissToast = useCallback(() => {
    setToast((current) => {
      if (current !== null) persistSeenWatermark(current.completedAt)
      return null
    })
  }, [persistSeenWatermark])

  const markAllRead = useCallback(() => {
    setUnreadDoneCount(0)
    persistSeenWatermark()
  }, [persistSeenWatermark])

  const remove = useCallback(async (id: string): Promise<void> => {
    await removeDownload(id)
    setRecentDone((prev) => prev.filter((item) => item.id !== id))
    setToast((prev) => (prev?.id === id ? null : prev))
    await load()
  }, [load])

  const stopSeeding = useCallback(async (id: string): Promise<void> => {
    const updated = await stopDownloadSeeding(id)
    if (!aliveRef.current) return
    setData((prev) => {
      if (prev === null) return prev
      const next = {
        ...prev,
        downloads: prev.downloads.map((task) => (task.id === updated.id ? updated : task)),
      }
      dataRef.current = next
      return next
    })
    await load()
  }, [load])

  const clearCompleted = useCallback(async (): Promise<void> => {
    const doneTasks = (dataRef.current?.downloads ?? []).filter((task) => task.state === 'done' && !task.seeding)
    if (doneTasks.length === 0) {
      markAllRead()
      return
    }
    const results = await Promise.allSettled(doneTasks.map((task) => removeDownload(task.id)))
    const removedIds = new Set<string>()
    let firstError: unknown = null
    results.forEach((result, index) => {
      if (result.status === 'fulfilled') {
        removedIds.add(doneTasks[index]!.id)
      } else if (firstError === null) {
        firstError = result.reason
      }
    })
    if (removedIds.size > 0) {
      setRecentDone((prev) => prev.filter((item) => !removedIds.has(item.id)))
      setToast((prev) => (prev !== null && removedIds.has(prev.id) ? null : prev))
    }
    markAllRead()
    await load()
    if (firstError !== null && aliveRef.current) {
      setError(errorText(firstError, '清理已完成下载失败'))
    }
  }, [load, markAllRead])

  const registerLibraryPlay = useCallback((fn: ((notice: CompletedNotice) => boolean) | null) => {
    libraryPlayRef.current = fn
  }, [])

  const triggerLibraryPlay = useCallback((notice: CompletedNotice): boolean => {
    return libraryPlayRef.current?.(notice) ?? false
  }, [])

  const hasActive = useMemo(
    () => data?.downloads.some(isTaskActive) ?? false,
    [data],
  )

  const value = useMemo<DownloadsContextValue>(() => ({
    data,
    error,
    hasActive,
    unreadDoneCount,
    recentDone,
    toast,
    dismissToast,
    markAllRead,
    refresh: load,
    remove,
    stopSeeding,
    clearCompleted,
    registerLibraryPlay,
    triggerLibraryPlay,
  }), [
    data,
    error,
    hasActive,
    unreadDoneCount,
    recentDone,
    toast,
    dismissToast,
    markAllRead,
    load,
    remove,
    stopSeeding,
    clearCompleted,
    registerLibraryPlay,
    triggerLibraryPlay,
  ])

  return <DownloadsContext.Provider value={value}>{children}</DownloadsContext.Provider>
}

export function useDownloads(): DownloadsContextValue {
  const ctx = useContext(DownloadsContext)
  if (ctx === null) {
    throw new Error('useDownloads 必须在 DownloadsProvider 内使用')
  }
  return ctx
}

/** 独立渲染的组件测试没有根布局时返回 null，避免崩溃 */
export function useDownloadsOptional(): DownloadsContextValue | null {
  return useContext(DownloadsContext)
}
