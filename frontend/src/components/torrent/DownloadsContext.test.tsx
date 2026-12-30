// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiAuthError } from '../../lib/api'
import { fetchDownloads, removeDownload, stopDownloadSeeding } from '../../lib/endpoints'
import type { DownloadTask } from '../../lib/endpoints'
import { mount } from '../../test/harness'
import { installLocalStorage } from '../../test/storage'
import {
  DOWNLOADS_ACTIVE_POLL_MS,
  DOWNLOADS_IDLE_POLL_MS,
  DownloadsProvider,
  SEEN_COMPLETED_AT_KEY,
  useDownloads,
  useDownloadsOptional,
} from './DownloadsContext'
import type { CompletedNotice, DownloadsContextValue } from './DownloadsContext'

vi.mock('../../lib/endpoints', async (original) => ({
  ...await original<typeof import('../../lib/endpoints')>(),
  fetchDownloads: vi.fn(),
  removeDownload: vi.fn(),
  stopDownloadSeeding: vi.fn(),
}))

const task = (extra: Partial<DownloadTask> = {}): DownloadTask => ({
  id: 'a'.repeat(40),
  title: '[LoliHouse] 葬送的芙莉莲 [01]',
  root: '/dl',
  state: 'downloading',
  addedAt: 1000,
  bytesDone: 0,
  peers: 2,
  seeders: 1,
  downRate: 1024,
  ...extra,
})

function setVisibility(state: DocumentVisibilityState): void {
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    value: state,
  })
  document.dispatchEvent(new Event('visibilitychange'))
}

async function mountProvider() {
  const ctx = { current: null as DownloadsContextValue | null }
  function Probe() {
    ctx.current = useDownloads()
    return null
  }
  const view = await mount(
    <DownloadsProvider>
      <Probe />
    </DownloadsProvider>,
  )
  return { ctx: ctx as { current: DownloadsContextValue }, ...view }
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-12-06T12:00:00Z'))
  installLocalStorage()
  setVisibility('visible')
  vi.mocked(fetchDownloads).mockReset()
  vi.mocked(removeDownload).mockReset().mockResolvedValue(undefined)
  vi.mocked(stopDownloadSeeding).mockReset()
})

afterEach(() => {
  setVisibility('visible')
  vi.useRealTimers()
})

describe('DownloadsContext', () => {
  it('在 Provider 之外：useDownloadsOptional 返回 null，useDownloads 抛错', async () => {
    let optionalValue: DownloadsContextValue | null = {} as DownloadsContextValue
    function OptionalProbe() {
      optionalValue = useDownloadsOptional()
      return null
    }
    const { unmount } = await mount(<OptionalProbe />)
    expect(optionalValue).toBeNull()
    await unmount()

    const spy = vi.spyOn(console, 'error').mockImplementation(() => {})
    function RequiredProbe() {
      useDownloads()
      return null
    }
    await expect(mount(<RequiredProbe />)).rejects.toThrow('DownloadsProvider')
    spy.mockRestore()
  })

  it('有活动任务时每 2 秒轮询，空闲时放慢到 15 秒；隐藏标签页暂停，回到可见立刻拉一次', async () => {
    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/dl', downloads: [task({ state: 'downloading' })] })
      .mockResolvedValueOnce({ dir: '/dl', downloads: [task({ state: 'metadata' })] })
      .mockResolvedValue({ dir: '/dl', downloads: [] })

    const { ctx, unmount } = await mountProvider()
    expect(fetchDownloads).toHaveBeenCalledTimes(1)
    expect(ctx.current.hasActive).toBe(true)

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(2)
    expect(ctx.current.hasActive).toBe(true)

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(3)
    expect(ctx.current.hasActive).toBe(false)

    // 空闲后 2 秒不拉，到 15 秒才拉
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(3)
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_IDLE_POLL_MS - DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(4)

    // 切到后台不再轮询
    await act(async () => { setVisibility('hidden') })
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_IDLE_POLL_MS * 3) })
    expect(fetchDownloads).toHaveBeenCalledTimes(4)

    // 切回前台立刻拉一次
    await act(async () => {
      setVisibility('visible')
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(fetchDownloads).toHaveBeenCalledTimes(5)

    await unmount()
  })

  it('遇到 ApiAuthError（401）后立即停止轮询且不报错刷屏', async () => {
    vi.mocked(fetchDownloads).mockRejectedValue(new ApiAuthError('缺少有效 token'))

    const { ctx, unmount } = await mountProvider()
    expect(fetchDownloads).toHaveBeenCalledTimes(1)
    expect(ctx.current.error).toBeNull()

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_IDLE_POLL_MS * 2) })
    expect(fetchDownloads).toHaveBeenCalledTimes(1)

    await act(async () => { setVisibility('hidden') })
    await act(async () => { setVisibility('visible') })
    expect(fetchDownloads).toHaveBeenCalledTimes(1)

    await unmount()
  })

  it('接口返回缺少 downloads 数组的畸形载荷时静默忽略，不抛异常', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({} as unknown as { dir: string; downloads: DownloadTask[] })

    const { ctx, unmount } = await mountProvider()
    expect(ctx.current.data).toBeNull()
    expect(ctx.current.error).toBeNull()
    expect(ctx.current.hasActive).toBe(false)
    expect(ctx.current.toast).toBeNull()

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_IDLE_POLL_MS * 2) })
    expect(fetchDownloads).toHaveBeenCalledTimes(1)

    await unmount()
  })

  it('全新浏览器首次轮询静默建立基线，不为历史已完成任务弹提示；后续新完成才会通知', async () => {
    const oldDone = task({
      id: '1'.repeat(40),
      name: '历史已完成作品',
      state: 'done',
      completedAt: 5000,
      paths: ['/dl/old.mkv'],
    })
    const active = task({
      id: '2'.repeat(40),
      name: '葬送的芙莉莲',
      state: 'downloading',
    })
    const newlyDone = task({
      id: '2'.repeat(40),
      name: '葬送的芙莉莲',
      state: 'done',
      completedAt: 9000,
      paths: ['/dl/frieren.mkv'],
    })

    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/dl', downloads: [oldDone, active] })
      .mockResolvedValue({ dir: '/dl', downloads: [oldDone, newlyDone] })

    const { ctx, unmount } = await mountProvider()
    expect(ctx.current.toast).toBeNull()
    expect(ctx.current.unreadDoneCount).toBe(0)
    expect(ctx.current.recentDone).toEqual([])
    expect(window.localStorage.getItem(SEEN_COMPLETED_AT_KEY)).toBe('5000')

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(ctx.current.toast).toEqual({
      id: '2'.repeat(40),
      title: '葬送的芙莉莲',
      paths: ['/dl/frieren.mkv'],
      completedAt: 9000,
    })
    expect(ctx.current.unreadDoneCount).toBe(1)
    expect(ctx.current.recentDone).toHaveLength(1)

    // 关闭提示或全部已读时持久化水位线
    await act(async () => { ctx.current.dismissToast() })
    expect(ctx.current.toast).toBeNull()
    expect(window.localStorage.getItem(SEEN_COMPLETED_AT_KEY)).toBe('9000')

    await act(async () => { ctx.current.markAllRead() })
    expect(ctx.current.unreadDoneCount).toBe(0)

    await unmount()
  })

  it('已有 localStorage 水位线时，首次轮询能识别离开期间新完成的任务', async () => {
    window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, '5000')
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/dl',
      downloads: [
        task({ id: '1'.repeat(40), name: '旧任务', state: 'done', completedAt: 4000, paths: ['/dl/a.mkv'] }),
        task({ id: '2'.repeat(40), name: '离开期间完成1', state: 'done', completedAt: 6000, paths: ['/dl/b.mkv'] }),
        task({ id: '3'.repeat(40), name: '离开期间完成2', state: 'done', completedAt: 8000, paths: ['/dl/c.mkv'] }),
      ],
    })

    const { ctx, unmount } = await mountProvider()
    expect(ctx.current.unreadDoneCount).toBe(2)
    expect(ctx.current.toast?.id).toBe('3'.repeat(40))
    expect(ctx.current.recentDone.map((item) => item.id)).toEqual(['3'.repeat(40), '2'.repeat(40)])

    await unmount()
  })

  it('remove 与 clearCompleted 会调用删除接口、清理已完成并刷新列表', async () => {
    const done1 = task({ id: '1'.repeat(40), name: '完成1', state: 'done', completedAt: 6000 })
    const done2 = task({ id: '2'.repeat(40), name: '完成2', state: 'done', completedAt: 7000 })
    const active = task({ id: '3'.repeat(40), name: '进行中', state: 'downloading' })

    window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, '5000')
    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/dl', downloads: [done1, done2, active] })
      .mockResolvedValueOnce({ dir: '/dl', downloads: [done2, active] })
      .mockResolvedValue({ dir: '/dl', downloads: [active] })

    const { ctx, unmount } = await mountProvider()
    expect(ctx.current.unreadDoneCount).toBe(2)

    await act(async () => { await ctx.current.remove(done1.id) })
    expect(removeDownload).toHaveBeenCalledWith(done1.id)
    expect(ctx.current.recentDone.map((item) => item.id)).toEqual([done2.id])

    await act(async () => { await ctx.current.clearCompleted() })
    expect(removeDownload).toHaveBeenCalledWith(done2.id)
    expect(removeDownload).not.toHaveBeenCalledWith(active.id)
    expect(ctx.current.unreadDoneCount).toBe(0)
    expect(ctx.current.toast).toBeNull()

    await unmount()
  })

  it('registerLibraryPlay 与 triggerLibraryPlay 正确派发媒体库快速播放回调', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({ dir: '/dl', downloads: [] })
    const { ctx, unmount } = await mountProvider()

    const sample: CompletedNotice = { id: 'a'.repeat(40), title: '芙莉莲', paths: ['/dl/1.mkv'], completedAt: 1000 }
    expect(ctx.current.triggerLibraryPlay(sample)).toBe(false)

    const handler = vi.fn(() => true)
    act(() => { ctx.current.registerLibraryPlay(handler) })
    expect(ctx.current.triggerLibraryPlay(sample)).toBe(true)
    expect(handler).toHaveBeenCalledExactlyOnceWith(sample)

    act(() => { ctx.current.registerLibraryPlay(null) })
    expect(ctx.current.triggerLibraryPlay(sample)).toBe(false)

    await unmount()
  })

  it('有做种中任务时即使 state 为 done 也保持 2 秒轮询，且 hasActive 仍为 false、不会重复弹完成提示', async () => {
    const seedingTask = task({
      id: '9'.repeat(40),
      name: '正在做种的新番',
      state: 'done',
      phase: 'done',
      seeding: true,
      upRate: 512 * 1024,
      uploadedBytes: 1024 * 1024,
      canStopSeeding: true,
      completedAt: 9000,
    })
    const stoppedTask = { ...seedingTask, seeding: false, upRate: 0, canStopSeeding: false }
    window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, '5000')
    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/dl', downloads: [seedingTask] })
      .mockResolvedValueOnce({ dir: '/dl', downloads: [seedingTask] })
      .mockResolvedValue({ dir: '/dl', downloads: [stoppedTask] })

    const { ctx, unmount } = await mountProvider()
    expect(fetchDownloads).toHaveBeenCalledTimes(1)
    expect(ctx.current.hasActive).toBe(false)
    expect(ctx.current.unreadDoneCount).toBe(1)

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(2)
    expect(ctx.current.unreadDoneCount).toBe(1)

    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(3)

    // 停止做种后退回 15 秒空闲轮询
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(3)
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOADS_IDLE_POLL_MS - DOWNLOADS_ACTIVE_POLL_MS) })
    expect(fetchDownloads).toHaveBeenCalledTimes(4)

    await unmount()
  })

  it('clearCompleted 会跳过做种中条目，stopSeeding 调用接口并更新任务状态后刷新', async () => {
    const donePlain = task({ id: '1'.repeat(40), name: '普通完成', state: 'done', phase: 'done', completedAt: 6000 })
    const doneSeeding = task({
      id: '2'.repeat(40),
      name: '做种中完成',
      state: 'done',
      phase: 'done',
      seeding: true,
      upRate: 256000,
      uploadedBytes: 4096,
      canStopSeeding: true,
      completedAt: 7000,
    })
    const stoppedSeeding: DownloadTask = { ...doneSeeding, seeding: false, upRate: 0, canStopSeeding: false }

    window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, '5000')
    vi.mocked(stopDownloadSeeding).mockResolvedValueOnce(stoppedSeeding)
    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/dl', downloads: [donePlain, doneSeeding] })
      .mockResolvedValueOnce({ dir: '/dl', downloads: [doneSeeding] })
      .mockResolvedValue({ dir: '/dl', downloads: [stoppedSeeding] })

    const { ctx, unmount } = await mountProvider()

    await act(async () => { await ctx.current.clearCompleted() })
    expect(removeDownload).toHaveBeenCalledTimes(1)
    expect(removeDownload).toHaveBeenCalledWith(donePlain.id)
    expect(removeDownload).not.toHaveBeenCalledWith(doneSeeding.id)
    expect(ctx.current.data?.downloads.map((d) => d.id)).toEqual([doneSeeding.id])

    await act(async () => { await ctx.current.stopSeeding(doneSeeding.id) })
    expect(stopDownloadSeeding).toHaveBeenCalledExactlyOnceWith(doneSeeding.id)
    expect(ctx.current.data?.downloads[0]?.seeding).toBe(false)
    expect(ctx.current.data?.downloads[0]?.canStopSeeding).toBe(false)
    expect(ctx.current.data?.downloads[0]?.uploadedBytes).toBe(4096)

    await unmount()
  })

  it('stopSeeding 接口失败时向上抛错且保留原做种状态', async () => {
    const doneSeeding = task({
      id: '2'.repeat(40),
      name: '做种中完成',
      state: 'done',
      phase: 'done',
      seeding: true,
      canStopSeeding: true,
    })
    vi.mocked(fetchDownloads).mockResolvedValue({ dir: '/dl', downloads: [doneSeeding] })
    vi.mocked(stopDownloadSeeding).mockRejectedValueOnce(new Error('停止做种失败'))

    const { ctx, unmount } = await mountProvider()
    await expect(act(async () => { await ctx.current.stopSeeding(doneSeeding.id) })).rejects.toThrow('停止做种失败')
    expect(ctx.current.data?.downloads[0]?.seeding).toBe(true)

    await unmount()
  })
})
