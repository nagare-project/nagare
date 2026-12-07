import type { HistoryLocation, RouterHistory } from '@tanstack/react-router'

export interface NavHistoryEntry {
  index: number
  href: string
  pathname: string
  search: string
  hash: string
}

export interface NavBackTarget {
  href: string
  pathname: string
  /** 负向历史步数：-1 走 router.history.back()，更小的值走 router.history.go(delta) */
  delta: number
  label: string
}

export interface NavHistoryState {
  entries: readonly NavHistoryEntry[]
  cursor: number
}

export type NavHistoryActionType = 'PUSH' | 'REPLACE' | 'BACK' | 'FORWARD' | 'GO'

/** 路由路径 → iOS 返回按钮上显示的上一页短标签 */
export function routeLabel(pathname: string): string {
  const clean = pathname.length > 1 && pathname.endsWith('/') ? pathname.slice(0, -1) : pathname
  switch (clean) {
    case '/':
    case '/discover':
      return '发现'
    case '/library':
      return '媒体库'
    case '/schedule':
      return '放送表'
    case '/seasonal':
      return '季度'
    case '/top':
      return '排行'
    case '/lists':
      return '我的追番'
    case '/settings':
      return '设置'
    case '/search':
      return '搜索'
    case '/torrents':
      return '磁力下载'
    case '/entry':
      return '作品详情'
    case '/extensions':
      return '扩展'
    case '/auto-downloader':
      return '自动下载'
    case '/debrid':
      return 'Debrid'
    default:
      if (clean.startsWith('/anime/')) return '作品详情'
      if (clean.startsWith('/watch/')) return '播放'
      return '返回'
  }
}

export function entryFromLocation(location: HistoryLocation): NavHistoryEntry {
  const rawIndex = location.state?.__TSR_index
  return {
    index: typeof rawIndex === 'number' && Number.isFinite(rawIndex) ? rawIndex : 0,
    href: location.href,
    pathname: location.pathname,
    search: location.search,
    hash: location.hash,
  }
}

/**
 * 页面身份键：用于跳过同一页内的 hash 切换（如 /settings#player → /settings#about）
 * 以及磁力搜索页内的关键词微调（/search → /search?q=a）；
 * 目录作品页（/entry?id=1 → /entry?id=2）是不同作品，保留 search 作为区分。
 */
export function pageKey(entry: Pick<NavHistoryEntry, 'pathname' | 'search'>): string {
  if (entry.pathname === '/search') return '/search'
  return `${entry.pathname}${entry.search}`
}

export function createInitialNavHistory(location: HistoryLocation): NavHistoryState {
  return {
    entries: [entryFromLocation(location)],
    cursor: 0,
  }
}

export function applyHistoryEvent(
  state: NavHistoryState,
  location: HistoryLocation,
  actionType: NavHistoryActionType,
): NavHistoryState {
  const next = entryFromLocation(location)
  const current = state.entries[state.cursor]

  if (actionType === 'REPLACE') {
    const entries = state.entries.slice()
    entries[state.cursor] = next
    return { entries, cursor: state.cursor }
  }

  if (actionType === 'PUSH') {
    if (current !== undefined && next.index === current.index) {
      const entries = state.entries.slice()
      entries[state.cursor] = next
      return { entries, cursor: state.cursor }
    }
    const head = state.entries.slice(0, state.cursor + 1)
    return { entries: [...head, next], cursor: head.length }
  }

  // BACK / FORWARD / GO：按 __TSR_index 在本次会话记录里定位
  const found = state.entries.findIndex((item) => item.index === next.index)
  if (found !== -1) {
    const entries = state.entries.slice()
    entries[found] = next
    return { entries, cursor: found }
  }

  // 跳到了本次会话记录范围之外（如刷新后再点浏览器后退）：重置起点，不向未知历史后退
  return { entries: [next], cursor: 0 }
}

/** 从当前指针往前找最近的另一页；找不到（直达、刷新、或仅同页切换过 hash）返回 null */
export function resolveBackTarget(state: NavHistoryState): NavBackTarget | null {
  const current = state.entries[state.cursor]
  if (current === undefined) return null
  const currentKey = pageKey(current)
  for (let i = state.cursor - 1; i >= 0; i -= 1) {
    const candidate = state.entries[i]!
    if (pageKey(candidate) === currentKey) continue
    const delta = candidate.index - current.index
    if (delta >= 0) return null
    return {
      href: candidate.href,
      pathname: candidate.pathname,
      delta,
      label: routeLabel(candidate.pathname),
    }
  }
  return null
}

export interface NavHistoryTracker {
  attach: () => () => void
  getBackTarget: () => NavBackTarget | null
  getState: () => NavHistoryState
  subscribe: (listener: () => void) => () => void
}

/**
 * 为指定的 RouterHistory 创建站内历史追踪器。
 * 订阅动作延迟到 attach()（在 RouterProvider 挂载后的 useEffect 中调用），
 * 避免在 RouterProvider 挂载前增加 history.subscribers 数量而影响 TanStack Router 的预加载重定向。
 */
export function createNavHistoryTracker(history: RouterHistory): NavHistoryTracker {
  let state = createInitialNavHistory(history.location)
  let backTarget = resolveBackTarget(state)
  const listeners = new Set<() => void>()

  function notifyIfChanged(): void {
    const nextTarget = resolveBackTarget(state)
    const changed =
      backTarget?.href !== nextTarget?.href ||
      backTarget?.delta !== nextTarget?.delta ||
      backTarget?.label !== nextTarget?.label
    if (changed) {
      backTarget = nextTarget
    }
    listeners.forEach((listener) => listener())
  }

  return {
    attach: () => {
      // 若在创建与 attach 之间发生了初始重定向（例如 /discover → /），同步当前入口为起点
      const current = state.entries[state.cursor]
      const loc = history.location
      if (current === undefined || (state.entries.length === 1 && current.href !== loc.href)) {
        state = createInitialNavHistory(loc)
        notifyIfChanged()
      }
      return history.subscribe(({ location, action }) => {
        state = applyHistoryEvent(state, location, action.type)
        notifyIfChanged()
      })
    },
    getBackTarget: () => backTarget,
    getState: () => state,
    subscribe: (listener) => {
      listeners.add(listener)
      return () => {
        listeners.delete(listener)
      }
    },
  }
}
