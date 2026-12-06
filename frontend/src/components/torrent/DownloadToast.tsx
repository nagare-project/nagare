import { useCallback, useEffect, useRef } from 'react'
import type { FocusEvent } from 'react'
import { useLocation, useNavigate, useRouter } from '@tanstack/react-router'
import { Icon } from '../ui/Icon'
import { useDownloadsOptional } from './DownloadsContext'
import type { CompletedNotice, DownloadsContextValue } from './DownloadsContext'
import './download-toast.css'

/** 仅在页面可见且未悬停/聚焦时倒计时 8 秒自动收起 */
export const DOWNLOAD_TOAST_AUTO_DISMISS_MS = 8000

function isPageVisible(): boolean {
  return typeof document === 'undefined' || document.visibilityState === 'visible'
}

/**
 * 底部全局下载完成提示胶囊（DESIGN.md「全局提示」）。
 * 在媒体库页给「立即播放」，其余页面给「去媒体库」；后台标签页不消耗倒计时，回到前台后走完 8 秒。
 */
export function DownloadToast() {
  const downloads = useDownloadsOptional()
  const router = useRouter({ warn: false })
  if (!downloads?.toast) return null
  if (router) {
    return <RouterBoundDownloadToast downloads={downloads} notice={downloads.toast} />
  }
  return (
    <DownloadToastView
      downloads={downloads}
      notice={downloads.toast}
      pathname={typeof window !== 'undefined' ? window.location.pathname : '/'}
      onNavigateLibrary={() => {
        if (typeof window !== 'undefined') window.location.assign('/library')
      }}
    />
  )
}

function RouterBoundDownloadToast({
  downloads,
  notice,
}: {
  downloads: DownloadsContextValue
  notice: CompletedNotice
}) {
  const pathname = useLocation({ select: (location) => location.pathname })
  const navigate = useNavigate()
  return (
    <DownloadToastView
      downloads={downloads}
      notice={notice}
      pathname={pathname}
      onNavigateLibrary={() => {
        void navigate({ to: '/library' })
      }}
    />
  )
}

function DownloadToastView({
  downloads,
  notice,
  pathname,
  onNavigateLibrary,
}: {
  downloads: DownloadsContextValue
  notice: CompletedNotice
  pathname: string
  onNavigateLibrary: () => void
}) {
  const { dismissToast, markAllRead, triggerLibraryPlay } = downloads
  const isOnLibrary = pathname === '/library'

  const remainingMsRef = useRef(DOWNLOAD_TOAST_AUTO_DISMISS_MS)
  const startedAtRef = useRef<number | null>(null)
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const hoveredRef = useRef(false)
  const focusedRef = useRef(false)

  const clearTimer = useCallback(() => {
    if (timerRef.current !== null) {
      clearTimeout(timerRef.current)
      timerRef.current = null
    }
  }, [])

  const pauseCountdown = useCallback(() => {
    clearTimer()
    if (startedAtRef.current !== null) {
      const elapsed = Date.now() - startedAtRef.current
      remainingMsRef.current = Math.max(0, remainingMsRef.current - elapsed)
      startedAtRef.current = null
    }
  }, [clearTimer])

  const syncCountdown = useCallback(() => {
    pauseCountdown()
    if (!isPageVisible() || hoveredRef.current || focusedRef.current) return
    if (remainingMsRef.current <= 0) {
      dismissToast()
      return
    }
    startedAtRef.current = Date.now()
    timerRef.current = setTimeout(() => {
      timerRef.current = null
      startedAtRef.current = null
      remainingMsRef.current = 0
      dismissToast()
    }, remainingMsRef.current)
  }, [dismissToast, pauseCountdown])

  // 每条新完成通知重新给满 8 秒可见倒计时
  useEffect(() => {
    remainingMsRef.current = DOWNLOAD_TOAST_AUTO_DISMISS_MS
    startedAtRef.current = null
    syncCountdown()
    const onVisibilityChange = () => {
      syncCountdown()
    }
    document.addEventListener('visibilitychange', onVisibilityChange)
    return () => {
      clearTimer()
      startedAtRef.current = null
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
  }, [notice.id, notice.completedAt, clearTimer, syncCountdown])

  function handleMouseEnter(): void {
    hoveredRef.current = true
    pauseCountdown()
  }

  function handleMouseLeave(): void {
    hoveredRef.current = false
    syncCountdown()
  }

  function handleFocus(): void {
    focusedRef.current = true
    pauseCountdown()
  }

  function handleBlur(event: FocusEvent<HTMLDivElement>): void {
    const next = event.relatedTarget
    if (next instanceof Node && event.currentTarget.contains(next)) return
    focusedRef.current = false
    syncCountdown()
  }

  function handleAction(): void {
    if (isOnLibrary) {
      triggerLibraryPlay(notice)
      dismissToast()
      markAllRead()
      return
    }
    dismissToast()
    markAllRead()
    onNavigateLibrary()
  }

  function handleClose(): void {
    dismissToast()
  }

  return (
    <div
      className="download-toast"
      role="status"
      aria-live="polite"
      onMouseEnter={handleMouseEnter}
      onMouseLeave={handleMouseLeave}
      onFocus={handleFocus}
      onBlur={handleBlur}
    >
      <span className="download-toast-icon" aria-hidden="true">
        <Icon name="check" size={18} />
      </span>
      <span className="download-toast-body">
        <span className="download-toast-title" title={notice.title}>{notice.title}</span>
        <span className="download-toast-text">已下载完成并加入媒体库</span>
      </span>
      <button type="button" className="download-toast-action" onClick={handleAction}>
        {isOnLibrary ? '立即播放' : '去媒体库'}
      </button>
      <button type="button" className="download-toast-close" aria-label="关闭提示" onClick={handleClose}>
        <Icon name="close" size={16} />
      </button>
    </div>
  )
}
