import { createMemoryHistory } from '@tanstack/react-router'
import { describe, expect, it, vi } from 'vitest'
import {
  applyHistoryEvent,
  createInitialNavHistory,
  createNavHistoryTracker,
  resolveBackTarget,
  routeLabel,
} from './navHistory'
import type { HistoryLocation } from '@tanstack/react-router'

function loc(href: string, index: number): HistoryLocation {
  const hashIdx = href.indexOf('#')
  const searchIdx = href.indexOf('?')
  const endPath =
    hashIdx > -1 && searchIdx > -1
      ? Math.min(hashIdx, searchIdx)
      : hashIdx > -1
        ? hashIdx
        : searchIdx > -1
          ? searchIdx
          : href.length
  const pathname = href.slice(0, endPath) || '/'
  const search = searchIdx > -1 ? href.slice(searchIdx, hashIdx > -1 ? hashIdx : undefined) : ''
  const hash = hashIdx > -1 ? href.slice(hashIdx) : ''
  return {
    href,
    pathname,
    search,
    hash,
    state: { __TSR_index: index },
  }
}

describe('routeLabel', () => {
  it.each([
    ['/', '发现'],
    ['/discover', '发现'],
    ['/library', '媒体库'],
    ['/library/', '媒体库'],
    ['/schedule', '放送表'],
    ['/seasonal', '季度'],
    ['/top', '排行'],
    ['/lists', '我的追番'],
    ['/settings', '设置'],
    ['/search', '搜索'],
    ['/torrents', '磁力下载'],
    ['/entry', '作品详情'],
    ['/anime/stardust', '作品详情'],
    ['/watch/file-1', '播放'],
    ['/extensions', '扩展'],
    ['/auto-downloader', '自动下载'],
    ['/debrid', 'Debrid'],
    ['/unknown-path', '返回'],
  ])('映射 %s → %s', (pathname, expected) => {
    expect(routeLabel(pathname)).toBe(expected)
  })
})

describe('navHistory 纯状态机', () => {
  it('直达打开时没有上一页', () => {
    const s0 = createInitialNavHistory(loc('/settings', 0))
    expect(resolveBackTarget(s0)).toBeNull()
  })

  it('线性跳转与逐步回退：/ → /entry?id=1 → /entry?id=2', () => {
    let state = createInitialNavHistory(loc('/', 0))
    state = applyHistoryEvent(state, loc('/entry?id=1', 1), 'PUSH')
    expect(resolveBackTarget(state)).toEqual({
      href: '/',
      pathname: '/',
      delta: -1,
      label: '发现',
    })

    // 不同作品（?id 变化）保留为独立页面，返回时回到上一部作品
    state = applyHistoryEvent(state, loc('/entry?id=2', 2), 'PUSH')
    expect(resolveBackTarget(state)).toEqual({
      href: '/entry?id=1',
      pathname: '/entry',
      delta: -1,
      label: '作品详情',
    })

    state = applyHistoryEvent(state, loc('/entry?id=1', 1), 'BACK')
    expect(resolveBackTarget(state)).toEqual({
      href: '/',
      pathname: '/',
      delta: -1,
      label: '发现',
    })

    state = applyHistoryEvent(state, loc('/', 0), 'BACK')
    expect(resolveBackTarget(state)).toBeNull()
  })

  it('设置页内切换 #hash：跳过同页历史，直接回到进入设置前的页面', () => {
    let state = createInitialNavHistory(loc('/library', 0))
    state = applyHistoryEvent(state, loc('/settings', 1), 'PUSH')
    state = applyHistoryEvent(state, loc('/settings#player', 2), 'PUSH')
    state = applyHistoryEvent(state, loc('/settings#about', 3), 'PUSH')

    expect(resolveBackTarget(state)).toEqual({
      href: '/library',
      pathname: '/library',
      delta: -3,
      label: '媒体库',
    })
  })

  it('直达设置页并切换 #hash 后仍无上一页（触发回退兜底，不卡在同页内）', () => {
    let state = createInitialNavHistory(loc('/settings', 0))
    state = applyHistoryEvent(state, loc('/settings#player', 1), 'PUSH')
    state = applyHistoryEvent(state, loc('/settings#about', 2), 'PUSH')
    expect(resolveBackTarget(state)).toBeNull()
  })

  it('磁力搜索页内改关键词：跳过同页搜索记录，回到进入搜索前的页面', () => {
    let state = createInitialNavHistory(loc('/torrents', 0))
    state = applyHistoryEvent(state, loc('/search', 1), 'PUSH')
    state = applyHistoryEvent(state, loc('/search?q=frieren', 2), 'PUSH')
    state = applyHistoryEvent(state, loc('/search?q=bocchi', 3), 'PUSH')

    expect(resolveBackTarget(state)).toEqual({
      href: '/torrents',
      pathname: '/torrents',
      delta: -3,
      label: '磁力下载',
    })
  })

  it('REPLACE（如 /discover 重定向到 /）原地替换，不留幽灵上一页', () => {
    let state = createInitialNavHistory(loc('/discover', 0))
    state = applyHistoryEvent(state, loc('/', 0), 'REPLACE')
    expect(resolveBackTarget(state)).toBeNull()

    state = applyHistoryEvent(state, loc('/entry?id=10', 1), 'PUSH')
    expect(resolveBackTarget(state)).toEqual({
      href: '/',
      pathname: '/',
      delta: -1,
      label: '发现',
    })
  })

  it('重复访问同一页面（/ → /entry?id=1 → /torrents → /entry?id=1）按真实历史顺序返回', () => {
    let state = createInitialNavHistory(loc('/', 0))
    state = applyHistoryEvent(state, loc('/entry?id=1', 1), 'PUSH')
    state = applyHistoryEvent(state, loc('/torrents', 2), 'PUSH')
    state = applyHistoryEvent(state, loc('/entry?id=1', 3), 'PUSH')

    expect(resolveBackTarget(state)).toEqual({
      href: '/torrents',
      pathname: '/torrents',
      delta: -1,
      label: '磁力下载',
    })
  })

  it('刷新后（起点 index > 0）或跳出本次会话历史范围时安全回落为 null', () => {
    // 模拟浏览器刷新在 index=4 的页面：本次会话栈只有当前一条
    let state = createInitialNavHistory(loc('/entry?id=99', 4))
    expect(resolveBackTarget(state)).toBeNull()

    // 浏览器原生后退到会话外的 index=3：重置起点，不向未知历史继续后退
    state = applyHistoryEvent(state, loc('/seasonal', 3), 'BACK')
    expect(resolveBackTarget(state)).toBeNull()
  })
})

describe('createNavHistoryTracker', () => {
  it('attach 后追踪 memory history 的 push / back / go 并通知订阅者，detach 后停止通知', () => {
    const history = createMemoryHistory({ initialEntries: ['/'] })
    const tracker = createNavHistoryTracker(history)
    const listener = vi.fn()
    const unsub = tracker.subscribe(listener)
    const detach = tracker.attach()

    expect(tracker.getBackTarget()).toBeNull()

    history.push('/settings')
    expect(tracker.getBackTarget()).toEqual({
      href: '/',
      pathname: '/',
      delta: -1,
      label: '发现',
    })
    expect(listener).toHaveBeenCalledTimes(1)

    history.push('/settings#player')
    expect(tracker.getBackTarget()).toEqual({
      href: '/',
      pathname: '/',
      delta: -2,
      label: '发现',
    })

    history.go(-2)
    expect(history.location.pathname).toBe('/')
    expect(tracker.getBackTarget()).toBeNull()

    detach()
    listener.mockClear()
    history.push('/torrents')
    expect(listener).not.toHaveBeenCalled()

    unsub()
  })

  it('在创建与 attach 之间发生重定向时，attach 自动同步起点', () => {
    const history = createMemoryHistory({ initialEntries: ['/discover'] })
    const tracker = createNavHistoryTracker(history)
    history.replace('/')
    const detach = tracker.attach()

    expect(tracker.getState().entries).toHaveLength(1)
    expect(tracker.getState().entries[0]?.pathname).toBe('/')
    expect(tracker.getBackTarget()).toBeNull()

    detach()
  })
})
