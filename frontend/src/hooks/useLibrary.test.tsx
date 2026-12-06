// @vitest-environment jsdom
// 扫描后后台在识别作品时定时刷新，识别完就停 —— 用 fake timers 测启停与容错。
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiAuthError } from '../lib/api'
import {
  addLibraryFolder,
  fetchLibrary,
  removeLibraryFolder,
  rescanLibrary,
} from '../lib/endpoints'
import type { LibraryData } from '../lib/endpoints'
import { mountHook } from '../test/harness'
import {
  AUTO_RESCAN_MIN_INTERVAL_MS,
  AUTO_RESCAN_PERIODIC_MS,
  IDENTIFY_PAUSED_POLL_MS,
  IDENTIFY_POLL_MS,
  IDENTIFY_WAITING_POLL_MS,
  resetAutoRescanForTest,
  useLibrary,
} from './useLibrary'

vi.mock('../lib/endpoints', () => ({
  fetchLibrary: vi.fn(),
  addLibraryFolder: vi.fn(),
  removeLibraryFolder: vi.fn(),
  rescanLibrary: vi.fn(),
}))

const NOW = 1_800_000_000_000
const FOLDER = { id: 'f1', path: '/anime', addedAt: 1 }
const IDLE: LibraryData = { folders: [], clusters: [], continueWatching: [], scannedAt: 1 }
const RUNNING: LibraryData = { ...IDLE, identify: { running: true, done: 3, total: 10 } }
const WAITING: LibraryData = { ...IDLE, identify: { running: false, done: 0, total: 0, waiting: true } }
const PAUSED: LibraryData = { ...IDLE, identify: { running: false, done: 0, total: 0, error: 'animego 暂时连不上' } }
const WITH_FOLDERS_RECENT: LibraryData = { ...IDLE, folders: [FOLDER], scannedAt: NOW }
const WITH_FOLDERS_STALE: LibraryData = {
  ...IDLE,
  folders: [FOLDER],
  scannedAt: NOW - AUTO_RESCAN_MIN_INTERVAL_MS - 1000,
}

async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
}

async function flushPromises(): Promise<void> {
  await act(async () => {
    await Promise.resolve()
    await Promise.resolve()
  })
}

let visibility: DocumentVisibilityState = 'visible'
const activeUnmounts: Array<() => Promise<void>> = []

async function mountLibraryHook(...args: Parameters<typeof mountHook<ReturnType<typeof useLibrary>>>) {
  const hook = await mountHook(...args)
  activeUnmounts.push(hook.unmount)
  return hook
}

beforeEach(() => {
  resetAutoRescanForTest()
  vi.useFakeTimers()
  vi.setSystemTime(NOW)
  vi.mocked(fetchLibrary).mockReset()
  vi.mocked(addLibraryFolder).mockReset()
  vi.mocked(removeLibraryFolder).mockReset()
  vi.mocked(rescanLibrary).mockReset().mockResolvedValue({ stats: { videos: 1, clusters: 1 } })
  visibility = 'visible'
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => visibility })
})

afterEach(async () => {
  while (activeUnmounts.length > 0) {
    const unmount = activeUnmounts.pop()!
    await unmount()
  }
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe('useLibrary', () => {
  it('后台识别作品期间定时刷新，识别完的那次响应之后不再刷新', async () => {
    vi.mocked(fetchLibrary).mockResolvedValueOnce(RUNNING).mockResolvedValueOnce(RUNNING).mockResolvedValue(IDLE)
    const hook = await mountLibraryHook(() => useLibrary({ watchIdentify: true }))
    expect(fetchLibrary).toHaveBeenCalledTimes(1)

    await advance(IDENTIFY_POLL_MS)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)
    await advance(IDENTIFY_POLL_MS)
    expect(fetchLibrary).toHaveBeenCalledTimes(3)
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: IDLE })

    await advance(IDENTIFY_POLL_MS * 5)
    expect(fetchLibrary).toHaveBeenCalledTimes(3)
    await hook.unmount()
  })

  it('不显示识别进度的页面不轮询', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(RUNNING)
    const hook = await mountLibraryHook(() => useLibrary())
    await advance(IDENTIFY_POLL_MS * 5)
    expect(fetchLibrary).toHaveBeenCalledTimes(1)
    await hook.unmount()
  })

  it('识别暂停（animego 不可用）时放慢刷新，等后端到点恢复', async () => {
    vi.mocked(fetchLibrary).mockResolvedValueOnce(PAUSED).mockResolvedValue(IDLE)
    const hook = await mountLibraryHook(() => useLibrary({ watchIdentify: true }))
    await advance(IDENTIFY_POLL_MS * 3)
    expect(fetchLibrary).toHaveBeenCalledTimes(1)
    await advance(IDENTIFY_PAUSED_POLL_MS)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: IDLE })
    await hook.unmount()
  })

  it('后台刷新失败时保留已经显示的内容，不换成错误页', async () => {
    vi.mocked(fetchLibrary).mockResolvedValueOnce(RUNNING).mockRejectedValue(new Error('服务重启中'))
    vi.spyOn(console, 'error').mockImplementation(() => {})
    const hook = await mountLibraryHook(() => useLibrary({ watchIdentify: true }))
    await advance(IDENTIFY_POLL_MS)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: RUNNING })
    await hook.unmount()
  })

  it('晚到的旧响应不覆盖新数据', async () => {
    let resolveSlow!: (data: LibraryData) => void
    vi.mocked(fetchLibrary)
      .mockReturnValueOnce(new Promise((done) => { resolveSlow = done }))
      .mockResolvedValueOnce(IDLE)
    const hook = await mountLibraryHook(() => useLibrary())
    await act(async () => { await hook.result.current.reload() })
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: IDLE })
    await act(async () => resolveSlow(RUNNING))
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: IDLE })
    await hook.unmount()
  })

  it('标签页不可见时不刷新，切回来立刻补一次', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(RUNNING)
    const hook = await mountLibraryHook(() => useLibrary({ watchIdentify: true }))
    visibility = 'hidden'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    await advance(IDENTIFY_POLL_MS * 5)
    expect(fetchLibrary).toHaveBeenCalledTimes(1)
    visibility = 'visible'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(fetchLibrary).toHaveBeenCalledTimes(2)
    await hook.unmount()
  })

  it('静默等待期（waiting）按 10 秒轮询，隐藏标签页时停止，识别结束后停止', async () => {
    vi.mocked(fetchLibrary)
      .mockResolvedValueOnce(WAITING)
      .mockResolvedValueOnce(WAITING)
      .mockResolvedValueOnce(RUNNING)
      .mockResolvedValue(IDLE)
    const hook = await mountLibraryHook(() => useLibrary({ watchIdentify: true }))
    expect(fetchLibrary).toHaveBeenCalledTimes(1)

    // 3 秒（running 周期）与 6 秒都不会提前轮询
    await advance(IDENTIFY_POLL_MS * 2)
    expect(fetchLibrary).toHaveBeenCalledTimes(1)

    // 到 10 秒才轮询第 2 次
    await advance(IDENTIFY_WAITING_POLL_MS - IDENTIFY_POLL_MS * 2)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)

    // 隐藏期间不轮询
    visibility = 'hidden'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    await advance(IDENTIFY_WAITING_POLL_MS * 3)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)

    // 切回可见立刻补一次（拿到 RUNNING）
    visibility = 'visible'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(fetchLibrary).toHaveBeenCalledTimes(3)

    // 切到 RUNNING 后按 3 秒拿到 IDLE 并停止轮询
    await advance(IDENTIFY_POLL_MS)
    expect(fetchLibrary).toHaveBeenCalledTimes(4)
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: IDLE })

    await advance(IDENTIFY_WAITING_POLL_MS * 3)
    expect(fetchLibrary).toHaveBeenCalledTimes(4)
    await hook.unmount()
  })

  it('未开启 autoRescan 时（默认 false）不会自动重扫', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(WITH_FOLDERS_STALE)
    const hook = await mountLibraryHook(() => useLibrary({ watchIdentify: true }))
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    await advance(AUTO_RESCAN_PERIODIC_MS * 2)
    expect(rescanLibrary).not.toHaveBeenCalled()
    await hook.unmount()
  })

  it('没有文件夹或刚扫过（< 60s）时挂载不立即重扫；上次扫描过久时挂载静默重扫一次', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(IDLE)
    const emptyHook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    await advance(AUTO_RESCAN_PERIODIC_MS * 2)
    expect(rescanLibrary).not.toHaveBeenCalled()
    await emptyHook.unmount()

    vi.mocked(fetchLibrary).mockResolvedValue({ ...WITH_FOLDERS_RECENT, scannedAt: Date.now() - 10_000 })
    const recentHook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).not.toHaveBeenCalled()
    await recentHook.unmount()

    resetAutoRescanForTest()
    vi.mocked(fetchLibrary).mockClear()
    vi.mocked(fetchLibrary).mockResolvedValue({
      ...WITH_FOLDERS_STALE,
      scannedAt: Date.now() - AUTO_RESCAN_MIN_INTERVAL_MS - 1000,
    })
    const staleHook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)
    await staleHook.unmount()
  })

  it('visibilitychange 与 window focus 按 60 秒节流触发静默重扫；隐藏态 focus 不触发', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(WITH_FOLDERS_RECENT)
    const hook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).not.toHaveBeenCalled()

    // 30 秒时 focus 被 60s 节流拦截
    await advance(30_000)
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    expect(rescanLibrary).not.toHaveBeenCalled()

    // 到 60 秒后 focus 触发重扫并静默刷新
    await advance(30_000)
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)

    // 紧接着同一时间再发 visibilitychange 不重复扫
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(rescanLibrary).toHaveBeenCalledTimes(1)

    // 隐藏态即使过了 60s 发 focus 也不触发（避免唤醒休眠磁盘）
    visibility = 'hidden'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    await advance(AUTO_RESCAN_MIN_INTERVAL_MS)
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    expect(rescanLibrary).toHaveBeenCalledTimes(1)

    // 切回可见时已满 60s，立刻补扫一次
    visibility = 'visible'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(rescanLibrary).toHaveBeenCalledTimes(2)
    await hook.unmount()
  })

  it('页面保持可见时每 120 秒周期重扫；隐藏或卸载后立刻取消定时器', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(WITH_FOLDERS_RECENT)
    const hook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).not.toHaveBeenCalled()

    await advance(AUTO_RESCAN_PERIODIC_MS - 1)
    expect(rescanLibrary).not.toHaveBeenCalled()

    await advance(1)
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    expect(fetchLibrary).toHaveBeenCalledTimes(2)

    await advance(AUTO_RESCAN_PERIODIC_MS)
    expect(rescanLibrary).toHaveBeenCalledTimes(2)
    expect(fetchLibrary).toHaveBeenCalledTimes(3)

    // 隐藏后不再周期重扫
    visibility = 'hidden'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    await advance(AUTO_RESCAN_PERIODIC_MS * 3)
    expect(rescanLibrary).toHaveBeenCalledTimes(2)

    // 切回可见后重新恢复周期定时器（若距上次已过 60s 会先扫一次再排下一轮）
    visibility = 'visible'
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(rescanLibrary).toHaveBeenCalledTimes(3)

    // 卸载后彻底停止
    await hook.unmount()
    await advance(AUTO_RESCAN_PERIODIC_MS * 3)
    expect(rescanLibrary).toHaveBeenCalledTimes(3)
  })

  it('自动重扫与在途扫描或手动增删/重扫互斥，且手动操作后重置 60 秒节流', async () => {
    let resolveAutoRescan!: (v: { stats: { videos: number; clusters: number } }) => void
    vi.mocked(fetchLibrary).mockResolvedValue(WITH_FOLDERS_STALE)
    vi.mocked(rescanLibrary).mockReturnValueOnce(new Promise((done) => { resolveAutoRescan = done }))

    const hook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    // 挂载触发的第 1 次自动重扫还在途
    expect(rescanLibrary).toHaveBeenCalledTimes(1)

    // 在途期间推进时间并触发 focus/visibility/周期定时器，均不得并发重扫
    await advance(AUTO_RESCAN_PERIODIC_MS)
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    await act(async () => { document.dispatchEvent(new Event('visibilitychange')) })
    expect(rescanLibrary).toHaveBeenCalledTimes(1)

    resolveAutoRescan({ stats: { videos: 2, clusters: 1 } })
    await flushPromises()
    expect(fetchLibrary).toHaveBeenCalledTimes(2)

    // 手动 addFolder 在途期间不触发自动重扫；完成后 60 秒内也不重复扫
    let resolveAdd!: (v: { folder: { id: string; path: string; addedAt: number }; stats: { videos: number; clusters: number } }) => void
    vi.mocked(addLibraryFolder).mockReturnValueOnce(new Promise((done) => { resolveAdd = done }))
    await advance(AUTO_RESCAN_MIN_INTERVAL_MS + 1000)
    // 此时 advance 可能已触发周期重扫前的 focus 测试：先重置计数便于观察
    vi.mocked(rescanLibrary).mockClear()
    const addPromise = hook.result.current.addFolder('/more')
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    expect(rescanLibrary).not.toHaveBeenCalled()
    resolveAdd({ folder: { id: 'f2', path: '/more', addedAt: 2 }, stats: { videos: 2, clusters: 1 } })
    await act(async () => { await addPromise })
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    expect(rescanLibrary).not.toHaveBeenCalled()

    // 手动 removeFolder 同样重置 60 秒节流
    vi.mocked(removeLibraryFolder).mockResolvedValueOnce(undefined)
    await advance(AUTO_RESCAN_MIN_INTERVAL_MS + 1000)
    vi.mocked(rescanLibrary).mockClear()
    await act(async () => { await hook.result.current.removeFolder('f2') })
    await act(async () => { window.dispatchEvent(new Event('focus')) })
    expect(rescanLibrary).not.toHaveBeenCalled()

    await hook.unmount()
  })

  it('静默自动重扫失败时只打日志并保留 ready 状态，不切到错误页；401 时切到 unauthorized', async () => {
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(fetchLibrary).mockResolvedValue(WITH_FOLDERS_STALE)
    vi.mocked(rescanLibrary).mockRejectedValueOnce(new Error('磁盘暂时不可用'))

    const hook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    await flushPromises()
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    expect(spy).toHaveBeenCalled()
    expect(hook.result.current.state).toEqual({ phase: 'ready', data: WITH_FOLDERS_STALE })
    await hook.unmount()

    resetAutoRescanForTest()
    vi.mocked(rescanLibrary).mockRejectedValueOnce(new ApiAuthError('token 失效'))
    const authHook = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    await flushPromises()
    expect(authHook.result.current.state).toEqual({ phase: 'unauthorized' })
    await authHook.unmount()
  })

  it('跨挂载共享节流与在途锁：慢扫描在途或失败后 60 秒内切回媒体库页不会重复重扫', async () => {
    let resolveSlow!: (v: { stats: { videos: number; clusters: number } }) => void
    vi.mocked(fetchLibrary).mockResolvedValue(WITH_FOLDERS_STALE)
    vi.mocked(rescanLibrary).mockReturnValueOnce(new Promise((done) => { resolveSlow = done }))

    const first = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    await first.unmount()

    // 上一页发起的重扫仍在途：重新挂载不并发第 2 次
    const second = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    resolveSlow({ stats: { videos: 1, clusters: 1 } })
    await flushPromises()
    await second.unmount()

    // 失败且后端 scannedAt 未前进：60 秒内重挂载不反复触发，满 60 秒后恢复可扫
    resetAutoRescanForTest()
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(rescanLibrary).mockClear().mockRejectedValueOnce(new Error('NAS 休眠超时'))
    const failedMount = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    await flushPromises()
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    await failedMount.unmount()

    await advance(30_000)
    const withinThrottle = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).toHaveBeenCalledTimes(1)
    await withinThrottle.unmount()

    await advance(30_000)
    const afterThrottle = await mountLibraryHook(() => useLibrary({ autoRescan: true }))
    expect(rescanLibrary).toHaveBeenCalledTimes(2)
    await afterThrottle.unmount()
  })
})
