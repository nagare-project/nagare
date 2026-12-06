// @vitest-environment jsdom
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router'
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchDownloads } from '../../lib/endpoints'
import type { DownloadTask } from '../../lib/endpoints'
import { mount } from '../../test/harness'
import { installLocalStorage } from '../../test/storage'
import {
  DownloadsProvider,
  SEEN_COMPLETED_AT_KEY,
  useDownloads,
} from './DownloadsContext'
import type { CompletedNotice, DownloadsContextValue } from './DownloadsContext'
import { DOWNLOAD_TOAST_AUTO_DISMISS_MS, DownloadToast } from './DownloadToast'

vi.mock('../../lib/endpoints', async (original) => ({
  ...await original<typeof import('../../lib/endpoints')>(),
  fetchDownloads: vi.fn(),
}))

const doneTask = (extra: Partial<DownloadTask> = {}): DownloadTask => ({
  id: 'a'.repeat(40),
  title: '[LoliHouse] 葬送的芙莉莲 [01]',
  name: '葬送的芙莉莲',
  root: '/dl',
  state: 'done',
  addedAt: 1000,
  completedAt: 9000,
  paths: ['/dl/frieren-01.mkv'],
  bytesDone: 1024,
  peers: 0,
  seeders: 0,
  downRate: 0,
  ...extra,
})

function setVisibility(state: DocumentVisibilityState): void {
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    value: state,
  })
  document.dispatchEvent(new Event('visibilitychange'))
}

async function mountToastAt(initialPath: string) {
  const ctx = { current: null as DownloadsContextValue | null }
  function Shell() {
    ctx.current = useDownloads()
    return <DownloadToast />
  }
  const rootRoute = createRootRoute({
    component: () => (
      <DownloadsProvider>
        <Shell />
      </DownloadsProvider>
    ),
  })
  const indexRoute = createRoute({ getParentRoute: () => rootRoute, path: '/', component: () => null })
  const libraryRoute = createRoute({ getParentRoute: () => rootRoute, path: '/library', component: () => null })
  const scheduleRoute = createRoute({ getParentRoute: () => rootRoute, path: '/schedule', component: () => null })
  const router = createRouter({
    routeTree: rootRoute.addChildren([indexRoute, libraryRoute, scheduleRoute]),
    history: createMemoryHistory({ initialEntries: [initialPath] }),
  })
  await router.load()
  const view = await mount(<RouterProvider router={router} />)
  return { router, ctx: ctx as { current: DownloadsContextValue }, ...view }
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.stubGlobal('scrollTo', vi.fn())
  installLocalStorage()
  window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, '5000')
  setVisibility('visible')
  vi.mocked(fetchDownloads).mockReset().mockResolvedValue({ dir: '/dl', downloads: [doneTask()] })
})

afterEach(() => {
  setVisibility('visible')
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe('DownloadToast', () => {
  it('非媒体库页展示「去媒体库」，点击后跳转到 /library 并收起提示、清空未读', async () => {
    const { router, ctx, container, unmount } = await mountToastAt('/schedule')
    const toast = container.querySelector('.download-toast')
    expect(toast).not.toBeNull()
    expect(toast?.textContent).toContain('葬送的芙莉莲')
    expect(toast?.textContent).toContain('已下载完成并加入媒体库')
    expect(ctx.current.unreadDoneCount).toBe(1)

    const action = container.querySelector<HTMLButtonElement>('.download-toast-action')!
    expect(action.textContent).toBe('去媒体库')
    await act(async () => { action.click() })
    await act(async () => { await Promise.resolve() })

    expect(router.state.location.pathname).toBe('/library')
    expect(container.querySelector('.download-toast')).toBeNull()
    expect(ctx.current.unreadDoneCount).toBe(0)
    await unmount()
  })

  it('在媒体库页展示「立即播放」，触发已注册的快速播放回调并留在 /library', async () => {
    const { router, ctx, container, unmount } = await mountToastAt('/library')
    const playSpy = vi.fn<(notice: CompletedNotice) => boolean>(() => true)
    act(() => { ctx.current.registerLibraryPlay(playSpy) })

    const action = container.querySelector<HTMLButtonElement>('.download-toast-action')!
    expect(action.textContent).toBe('立即播放')
    await act(async () => { action.click() })

    expect(playSpy).toHaveBeenCalledTimes(1)
    expect(playSpy.mock.calls[0]?.[0]?.title).toBe('葬送的芙莉莲')
    expect(router.state.location.pathname).toBe('/library')
    expect(container.querySelector('.download-toast')).toBeNull()
    expect(ctx.current.unreadDoneCount).toBe(0)
    await unmount()
  })

  it('在媒体库页当快速播放回调返回 false 时，同样停留在 /library 并收起提示', async () => {
    const { router, ctx, container, unmount } = await mountToastAt('/library')
    const playSpy = vi.fn(() => false)
    act(() => { ctx.current.registerLibraryPlay(playSpy) })

    const action = container.querySelector<HTMLButtonElement>('.download-toast-action')!
    await act(async () => { action.click() })

    expect(playSpy).toHaveBeenCalledTimes(1)
    expect(router.state.location.pathname).toBe('/library')
    expect(container.querySelector('.download-toast')).toBeNull()
    await unmount()
  })

  it('点击关闭按钮立刻收起提示', async () => {
    const { container, unmount } = await mountToastAt('/')
    expect(container.querySelector('.download-toast')).not.toBeNull()
    const close = container.querySelector<HTMLButtonElement>('button[aria-label="关闭提示"]')!
    await act(async () => { close.click() })
    expect(container.querySelector('.download-toast')).toBeNull()
    await unmount()
  })

  it('可见时 8 秒自动收起；后台隐藏期间不消耗倒计时，回到前台后再给满剩余时间', async () => {
    // 后台完成：切到 hidden 再挂载，先让 Provider 拉到完成事件（模拟后台完成）
    const { container, unmount } = await mountToastAt('/')
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 走过 3 秒后切到后台
    await act(async () => { await vi.advanceTimersByTimeAsync(3000) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    await act(async () => { setVisibility('hidden') })
    // 后台呆 30 秒也不收起
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 回到前台后还有 5 秒
    await act(async () => { setVisibility('visible') })
    await act(async () => { await vi.advanceTimersByTimeAsync(4900) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(container.querySelector('.download-toast')).toBeNull()
    await unmount()
  })

  it('在后台标签页期间出现提示时不开始倒计时，回到前台后再给满 8 秒', async () => {
    vi.mocked(fetchDownloads).mockResolvedValueOnce({ dir: '/dl', downloads: [] })
      .mockResolvedValue({ dir: '/dl', downloads: [doneTask()] })

    const { ctx, container, unmount } = await mountToastAt('/')
    expect(container.querySelector('.download-toast')).toBeNull()

    // 切到后台并手动触发一次刷新（模拟后台完成）
    await act(async () => { setVisibility('hidden') })
    await act(async () => { await ctx.current.refresh() })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 后台经过很久仍不会自动收起
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 切回前台后从满 8 秒开始倒计时
    await act(async () => {
      setVisibility('visible')
      await Promise.resolve()
    })
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOAD_TOAST_AUTO_DISMISS_MS - 100) })
    expect(container.querySelector('.download-toast')).not.toBeNull()
    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(container.querySelector('.download-toast')).toBeNull()
    await unmount()
  })

  it('鼠标悬停与键盘聚焦都会暂停 8 秒自动收起，移开后继续倒计时', async () => {
    const { container, unmount } = await mountToastAt('/')
    const toast = container.querySelector<HTMLDivElement>('.download-toast')!

    // 悬停暂停（React 的 onMouseEnter 在 jsdom 下由 mouseover 冒泡合成）
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    await act(async () => { toast.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOAD_TOAST_AUTO_DISMISS_MS * 2) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 移开恢复（剩余 6000ms）
    await act(async () => { toast.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body })) })
    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 键盘聚焦按钮再次暂停，并在内部按钮间切换焦点时不误恢复
    const action = container.querySelector<HTMLButtonElement>('.download-toast-action')!
    const close = container.querySelector<HTMLButtonElement>('.download-toast-close')!
    await act(async () => { action.focus() })
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOAD_TOAST_AUTO_DISMISS_MS * 2) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    await act(async () => { close.focus() })
    await act(async () => { await vi.advanceTimersByTimeAsync(DOWNLOAD_TOAST_AUTO_DISMISS_MS) })
    expect(container.querySelector('.download-toast')).not.toBeNull()

    // 移出焦点后走完剩余 4000ms
    await act(async () => { close.blur() })
    await act(async () => { await vi.advanceTimersByTimeAsync(3900) })
    expect(container.querySelector('.download-toast')).not.toBeNull()
    await act(async () => { await vi.advanceTimersByTimeAsync(200) })
    expect(container.querySelector('.download-toast')).toBeNull()

    await unmount()
  })
})
