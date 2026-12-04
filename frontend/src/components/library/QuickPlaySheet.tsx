import { useEffect, useId, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent as ReactKeyboardEvent, MouseEvent as ReactMouseEvent, PointerEvent as ReactPointerEvent } from 'react'
import { RouteLink } from '../catalog/RouteLink'
import { inFlight } from '../../lib/busy'
import { isBackdropEvent } from '../../lib/dialog'
import { fetchEpisodeOffset } from '../../lib/episodeOffset'
import type { EpisodeOffset } from '../../lib/episodeOffset'
import { errorText, formatEpisode } from '../../lib/format'
import { isPlayable, mergeSeries, remapClusterEpisodes, seriesProgress } from '../../lib/librarySeries'
import type { LibrarySeries, SeriesProgress } from '../../lib/librarySeries'
import type { LibraryItem } from '../../lib/endpoints'
import { posterToneStyle } from '../../lib/posterTones'
import { nextLibraryEpisode } from '../media/MediaPlayButton'
import { Icon } from '../ui/Icon'
import './quick-play-sheet.css'

export interface QuickPlaySheetProps {
  /** 要展示的作品；为 null 时弹窗保持关闭 */
  series: LibrarySeries | null
  /** 触发打开弹窗的元素：关闭时把焦点还给它（点「查看作品详情」跳走时不还） */
  opener?: HTMLElement | null
  /** 当前正在播放的文件 id */
  activeFileId: string | null
  /** 父层正在发起播放请求的文件 id */
  pendingFileId: string | null
  /** 发起播放；resolve 后弹窗自动关闭，throw 时留在弹窗内展示错误 */
  onPlay: (fileId: string) => Promise<void> | void
  /** 弹窗关闭后的清理回调 */
  onClose: () => void
}

function isComposing(event: ReactKeyboardEvent<Element>): boolean {
  return event.nativeEvent.isComposing || event.keyCode === 229
}

function stripExtension(fileName: string): string {
  const dot = fileName.lastIndexOf('.')
  return dot > 0 ? fileName.slice(0, dot) : fileName
}

function quickPlayPrimaryLabel(next: LibraryItem, progress: SeriesProgress): string {
  if (next.episode === null) {
    return next.progress && next.progress.positionSec > 0 && !next.progress.completed ? '继续播放' : '播放'
  }
  const ep = formatEpisode(next.episode)
  if (progress.total > 0 && progress.completed >= progress.total) return `重播第 ${ep} 集`
  if (progress.started > 0) return `继续播放第 ${ep} 集`
  return `播放第 ${ep} 集`
}

function seriesStatusText(progress: SeriesProgress, total: number): string {
  if (progress.started === 0 && progress.completed === 0) return '未开始'
  if (total > 0 && progress.completed >= total) return '已看完'
  return `已看 ${progress.completed} / ${total}`
}

/**
 * 媒体库点击已识别作品卡时弹出的快速播放选集面板（参考 animego SeriesDetailSheet）。
 * 使用原生模态 <dialog>：支持 Esc / 遮罩点击 / 关闭按钮，关闭后把焦点还回卡片按钮；
 * 非阻塞拉取跨季集号偏移，以准确季内集号展示同时仍以原始 fileId 发起播放。
 */
export function QuickPlaySheet({ series, opener = null, activeFileId, pendingFileId, onPlay, onClose }: QuickPlaySheetProps) {
  const dialog = useRef<HTMLDialogElement>(null)
  const downOnBackdrop = useRef(false)
  const restoreFocus = useRef(true)
  const lastOpener = useRef<HTMLElement | null>(null)
  const playingRef = useRef(false)
  const openSessionRef = useRef(0)
  const headingId = useId()

  const [failedCover, setFailedCover] = useState<string>()
  const [localPending, setLocalPending] = useState(false)
  const [playError, setPlayError] = useState<string | null>(null)
  const [offsetState, setOffsetState] = useState<{ anilistId: number; offset: EpisodeOffset } | null>(null)

  if (series !== null && opener !== null) {
    lastOpener.current = opener
  }

  const anilistId = series?.work?.anilistId
  const seriesKey = series?.key ?? null

  useEffect(() => {
    openSessionRef.current += 1
    setPlayError(null)
    setLocalPending(false)
    playingRef.current = false
  }, [seriesKey])

  useEffect(() => {
    if (series === null || anilistId === undefined) return
    const controller = new AbortController()
    fetchEpisodeOffset(anilistId, controller.signal).then(
      (data) => {
        if (!controller.signal.aborted) setOffsetState({ anilistId, offset: data })
      },
      () => {},
    )
    return () => controller.abort()
  }, [series !== null, anilistId])

  useEffect(() => {
    const element = dialog.current
    if (!element) return
    if (series !== null && !element.open) {
      restoreFocus.current = true
      element.showModal()
    } else if (series === null && element.open) {
      element.close()
    }
  }, [series])

  const episodeOffset = anilistId !== undefined && offsetState?.anilistId === anilistId ? offsetState.offset : undefined

  const merged = useMemo(
    () => (series ? mergeSeries(series.clusters, { offset: episodeOffset }) : null),
    [series, episodeOffset],
  )

  const playable = useMemo(() => {
    if (!merged) return []
    return merged.cluster.groups
      .flatMap((group) => group.items)
      .filter(isPlayable)
      .sort((a, b) => (a.episode ?? Infinity) - (b.episode ?? Infinity))
  }, [merged])

  const remappedClusters = useMemo(
    () => (series ? (episodeOffset ? series.clusters.map((c) => remapClusterEpisodes(c, undefined, episodeOffset)) : series.clusters) : []),
    [series, episodeOffset],
  )

  const progress = useMemo(
    () => (remappedClusters.length > 0 ? seriesProgress(remappedClusters) : { total: 0, completed: 0, started: 0 }),
    [remappedClusters],
  )

  const next = useMemo(() => (merged ? nextLibraryEpisode(merged.cluster) : undefined), [merged])

  const isBusy = pendingFileId !== null || localPending

  function handleDialogClose(): void {
    const target = lastOpener.current
    lastOpener.current = null
    const shouldRestore = restoreFocus.current
    restoreFocus.current = true
    onClose()
    if (shouldRestore && target?.isConnected) {
      target.focus({ preventScroll: true })
    }
  }

  function handleKeyDown(event: ReactKeyboardEvent<HTMLDialogElement>): void {
    if (event.key !== 'Escape') return
    if (isComposing(event)) {
      event.preventDefault()
      event.stopPropagation()
      return
    }
    event.preventDefault()
    dialog.current?.close()
  }

  function handlePointerDown(event: ReactPointerEvent<HTMLDialogElement>): void {
    downOnBackdrop.current = dialog.current !== null && isBackdropEvent(dialog.current, event)
  }

  function handleDialogClick(event: ReactMouseEvent<HTMLDialogElement>): void {
    if (downOnBackdrop.current && dialog.current && isBackdropEvent(dialog.current, event)) {
      dialog.current.close()
    }
    downOnBackdrop.current = false
  }

  async function triggerPlay(fileId: string): Promise<void> {
    if (isBusy || playingRef.current) return
    const session = openSessionRef.current
    playingRef.current = true
    setLocalPending(true)
    setPlayError(null)
    try {
      await onPlay(fileId)
      if (openSessionRef.current === session) dialog.current?.close()
    } catch (err) {
      if (openSessionRef.current === session) setPlayError(errorText(err, '播放失败'))
    } finally {
      if (openSessionRef.current === session) {
        playingRef.current = false
        setLocalPending(false)
      }
    }
  }

  const cover = series?.cover
  const hasCover = cover !== undefined && cover !== '' && failedCover !== cover
  const total = playable.length > 0 ? playable.length : progress.total
  const primaryLabel = next ? quickPlayPrimaryLabel(next, progress) : null

  return (
    <dialog
      ref={dialog}
      className="quick-sheet"
      aria-labelledby={series ? headingId : undefined}
      onClose={handleDialogClose}
      onKeyDown={handleKeyDown}
      onPointerDown={handlePointerDown}
      onClick={handleDialogClick}
    >
      {series && (
        <div className="quick-sheet-inner" style={posterToneStyle(series.posterTones)}>
          <div className="quick-sheet-glow" aria-hidden="true" />
          <button
            type="button"
            className="quick-sheet-close"
            aria-label="关闭"
            onClick={() => dialog.current?.close()}
          >
            <Icon name="close" size={18} />
          </button>

          <div className="quick-sheet-hero">
            <div className="quick-sheet-poster">
              {hasCover ? (
                <img src={cover} alt="" onError={() => setFailedCover(cover)} />
              ) : (
                <span className="quick-sheet-blank" aria-hidden="true">流</span>
              )}
            </div>
            <div className="quick-sheet-info">
              <h2 id={headingId} className="quick-sheet-title">{series.title}</h2>
              <p className="quick-sheet-meta">
                <span>{total} 集</span>
                <span aria-hidden="true">·</span>
                <span>{seriesStatusText(progress, total)}</span>
                {series.clusters.length > 1 && (
                  <span className="quick-sheet-tag">{series.clusters.length} 个版本</span>
                )}
              </p>
              <div className="quick-sheet-actions">
                {next && primaryLabel && (
                  <button
                    type="button"
                    className="btn btn--primary"
                    {...inFlight(isBusy, () => void triggerPlay(next.fileId))}
                  >
                    <Icon name="play" size={15} />
                    {primaryLabel}
                  </button>
                )}
                {series.work && (
                  <RouteLink
                    to="/entry"
                    search={{ id: series.work.anilistId }}
                    className="quick-sheet-detail"
                    onClick={() => {
                      restoreFocus.current = false
                      if (dialog.current?.open) dialog.current.close()
                      else onClose()
                    }}
                  >
                    查看作品详情
                    <Icon name="right" size={14} />
                  </RouteLink>
                )}
              </div>
              {playError && <p className="quick-sheet-error" role="alert">{playError}</p>}
            </div>
          </div>

          <div className="quick-sheet-episodes">
            <div className="quick-sheet-ep-head">
              <h3 className="quick-sheet-ep-title">快速选集</h3>
              {playable.length > 0 && (
                <span className="quick-sheet-ep-count">共 {playable.length} 集</span>
              )}
            </div>
            {playable.length > 0 ? (
              <div className="ep-chips" role="group" aria-label="快速选集">
                {playable.map((item) => {
                  const isPlaying = activeFileId !== null && item.fileId === activeFileId
                  const isNext = next !== undefined && item.fileId === next.fileId
                  const isWatched = item.progress?.completed === true
                  const isNumbered = item.episode !== null
                  const label = isNumbered
                    ? formatEpisode(item.episode!)
                    : playable.length === 1
                      ? '正片'
                      : stripExtension(item.fileName)
                  const stateHint = isPlaying ? '（正在播放）' : isNext ? '（接下来）' : isWatched ? '（已看完）' : ''
                  const ariaLabel = isNumbered ? `第 ${label} 集${stateHint}` : `${label}${stateHint}`
                  const chipClass = [
                    'ep-chip',
                    !isNumbered && playable.length > 1 ? 'ep-chip--wide' : !isNumbered ? 'ep-chip--movie' : '',
                    isPlaying ? 'ep-chip--playing' : isNext ? 'ep-chip--next' : isWatched ? 'ep-chip--watched' : '',
                  ].filter(Boolean).join(' ')
                  return (
                    <button
                      key={item.fileId}
                      type="button"
                      className={chipClass}
                      aria-label={ariaLabel}
                      aria-current={isPlaying ? 'true' : undefined}
                      title={item.fileName}
                      {...inFlight(isBusy, () => void triggerPlay(item.fileId))}
                    >
                      <span className="ep-chip-label">{label}</span>
                    </button>
                  )
                })}
              </div>
            ) : (
              <p className="quick-sheet-ep-empty">暂无可播正片，可在作品详情页查看全部文件。</p>
            )}
          </div>
        </div>
      )}
    </dialog>
  )
}
