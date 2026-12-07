import { createContext, useContext, useEffect, useMemo, useSyncExternalStore } from 'react'
import type { ReactNode } from 'react'
import { useRouter } from '@tanstack/react-router'
import { createNavHistoryTracker } from '../../lib/navHistory'
import type { NavBackTarget, NavHistoryTracker } from '../../lib/navHistory'

const NavHistoryContext = createContext<NavHistoryTracker | null>(null)

const NOOP_SUBSCRIBE = () => () => {}
const NULL_SNAPSHOT = (): NavBackTarget | null => null

/**
 * 在 RootLayout 挂接站内历史追踪，供所有子页的 PageBack 读取上一页路径与标签。
 * 未包裹在 Provider 内（独立挂载的组件测试）时 useNavBackTarget 安全返回 null。
 */
export function NavHistoryProvider({ children }: { children: ReactNode }) {
  const router = useRouter({ warn: false })
  const tracker = useMemo(
    () => (router?.history ? createNavHistoryTracker(router.history) : null),
    [router],
  )

  useEffect(() => {
    if (!tracker) return
    return tracker.attach()
  }, [tracker])

  return <NavHistoryContext.Provider value={tracker}>{children}</NavHistoryContext.Provider>
}

export function useNavBackTarget(): NavBackTarget | null {
  const tracker = useContext(NavHistoryContext)
  return useSyncExternalStore(
    tracker ? tracker.subscribe : NOOP_SUBSCRIBE,
    tracker ? tracker.getBackTarget : NULL_SNAPSHOT,
    NULL_SNAPSHOT,
  )
}
