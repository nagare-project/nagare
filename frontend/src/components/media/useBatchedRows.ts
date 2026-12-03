import { useCallback, useEffect, useState, type RefObject } from 'react'

// 分批渲染磁力列表：先画 40 条，等读者自己滚近末尾（滚轮、手指、键盘）或点击「显示更多」再追加 40 条，
// 避免热门作品上百条同时排版卡顿。

export const BATCH_SIZE = 40

/** 列表底部进入视口下方这么远之内就开始预备下一批 */
const NEAR_END_PX = 600

/** 键盘焦点落到最后几行时提前加载下一批 */
const FOCUS_TAIL_ROWS = 3

const SCROLL_KEYS = new Set([' ', 'PageDown', 'ArrowDown', 'End'])

function isTextEntry(target: EventTarget | null): boolean {
  return (
    target instanceof HTMLElement &&
    (target.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(target.tagName))
  )
}

export function useBatchedRows(
  total: number,
  resetKey: string,
  scrollRef: RefObject<HTMLElement | null>,
  endRef: RefObject<HTMLElement | null>,
): { limit: number; more: () => void } {
  const [state, setState] = useState({ key: resetKey, limit: BATCH_SIZE })
  const limit = state.key === resetKey ? state.limit : BATCH_SIZE

  const more = useCallback(() => {
    setState((prev) => ({
      key: resetKey,
      limit: (prev.key === resetKey ? prev.limit : BATCH_SIZE) + BATCH_SIZE,
    }))
  }, [resetKey])

  useEffect(() => {
    const root = scrollRef.current
    const end = endRef.current
    if (!root || !end || limit >= total || typeof IntersectionObserver === 'undefined') return
    let near = false
    let byHand = false
    let fired = false
    const load = () => {
      if (fired) return
      fired = true
      more()
    }
    const maybeLoad = () => {
      if (near && byHand) load()
    }
    const onHand = () => {
      byHand = true
      maybeLoad()
    }
    const onKey = (e: KeyboardEvent) => {
      if (SCROLL_KEYS.has(e.key) && !isTextEntry(e.target)) onHand()
    }
    const onFocus = (e: FocusEvent) => {
      const row = e.target instanceof Element ? e.target.closest<HTMLElement>('[data-row]') : null
      if (row && Number(row.dataset.row) >= limit - FOCUS_TAIL_ROWS) load()
    }
    const observer = new IntersectionObserver(
      (entries) => {
        near = entries[entries.length - 1]?.isIntersecting ?? false
        maybeLoad()
      },
      { root, rootMargin: `0px 0px ${NEAR_END_PX}px 0px` },
    )
    observer.observe(end)
    root.addEventListener('scroll', maybeLoad, { passive: true })
    root.addEventListener('wheel', onHand, { passive: true })
    root.addEventListener('touchmove', onHand, { passive: true })
    root.addEventListener('keydown', onKey)
    root.addEventListener('focusin', onFocus)
    return () => {
      observer.disconnect()
      root.removeEventListener('scroll', maybeLoad)
      root.removeEventListener('wheel', onHand)
      root.removeEventListener('touchmove', onHand)
      root.removeEventListener('keydown', onKey)
      root.removeEventListener('focusin', onFocus)
    }
  }, [limit, total, more, scrollRef, endRef])

  return { limit: Math.min(limit, total), more }
}
