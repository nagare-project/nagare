import { useEffect, useId, useRef, useState, type CSSProperties, type KeyboardEvent as ReactKeyboardEvent, type MouseEvent as ReactMouseEvent, type PointerEvent as ReactPointerEvent } from 'react'
import { isBackdropEvent } from '../../lib/dialog'
import { addDownload, fetchSettings, fetchSources, searchMagnets, streamPluginMagnets } from '../../lib/endpoints'
import type { MagnetSearchContext, SearchItem, SearchResult, SourceOutcome, SourcesData, TorrentPlayRequest } from '../../lib/endpoints'
import { fetchEpisodeOffset, usableOffset } from '../../lib/episodeOffset'
import { errorText } from '../../lib/format'
import { isComposing } from '../../lib/ime'
import { useTorrentPlayback } from '../torrent/TorrentPlayContext'
import { Icon } from '../ui/Icon'
import { magnetToneVars, type TitleVariantKind } from './magnetModel'
import s from './MagnetPanel.module.css'
import { catalogIdentity, defaultTorrentEpisode, extraKindsFor, playbackHints, seasonOfTitle } from './releaseEpisodes'
import { releaseKey, TorrentReleaseResults } from './TorrentReleaseResults'
import type { MediaSummary } from './types'

/** 本机规则的结果 */
type LocalState =
  | { phase: 'idle' }
  | { phase: 'searching' }
  | { phase: 'ready'; query: string; allTitles: boolean; result: SearchResult; sources: SourcesData; engineDown: boolean }
  | { phase: 'error'; query: string; allTitles: boolean; message: string }

/** 插件 BT 来源的流式结果 */
interface PluginState {
  token: number
  episode: number
  scope: 'all' | 'episode' | null
  items: SearchItem[]
  outcomes: SourceOutcome[]
  pending: boolean
  error: string | null
}

const EMPTY_SOURCES: SourcesData = {
  sources: [],
  rules: { remoteUrl: '', localDir: '', dir: '', loaded: 0, errors: [], lastLoadedAt: null, lastSyncAt: null },
}

/**
 * 目录作品的磁力抽屉入口（桌面端右侧 620px 抽屉，移动端 <768px 底部面板）。
 * 支持按全标题（id/别名）或单语言/关键词搜索、按字幕组与简繁字幕过滤、连播季集号换算、
 * 边下边播 / 整部下载 / 一键复制磁力链接。
 */
export function MediaTorrentButton({ media, onOpenChange, inline = false, drawer = false }: {
  media: MediaSummary
  onOpenChange?: (open: boolean) => void
  inline?: boolean
  drawer?: boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const panelRef = useRef<HTMLDivElement>(null)
  const scrimRef = useRef<HTMLDivElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const downOnBackdrop = useRef(false)
  const headingId = useId()
  const kickerId = useId()
  const requestVersion = useRef(0)
  const pluginAbort = useRef<AbortController | null>(null)
  const pluginRequest = useRef(0)
  const pluginInterrupted = useRef(false)
  const currentMedia = useRef(media.id)
  currentMedia.current = media.id

  const torrent = useTorrentPlayback()
  const [openState, setOpenState] = useState(inline)
  const [query, setQuery] = useState('')
  const [variant, setVariant] = useState<TitleVariantKind | null>(null)
  const [local, setLocal] = useState<LocalState>({ phase: 'idle' })
  const [plugin, setPlugin] = useState<PluginState | null>(null)
  const [offset, setOffset] = useState<number | undefined>(undefined)
  const [downloads, setDownloads] = useState<Record<string, 'adding' | 'added'>>({})
  const [downloadNotice, setDownloadNotice] = useState<{ tone: 'ok' | 'err'; text: string } | null>(null)

  const legacyEpisode = defaultTorrentEpisode(media)
  const defaultSearchTerm = media.title.trim() || media.title
  const lastSearch = useRef<{ query: string; allTitles: boolean }>({ query: defaultSearchTerm, allTitles: true })

  useEffect(() => () => {
    requestVersion.current += 1
    pluginAbort.current?.abort()
  }, [])

  // 非阻塞获取跨季连续编号的集号偏移量（例如第二季第 23 集减去前作 14 集 -> 第 9 集）。
  useEffect(() => {
    if (!openState && !inline) return
    const controller = new AbortController()
    const targetId = media.id
    fetchEpisodeOffset(targetId, controller.signal).then(
      (data) => {
        if (!controller.signal.aborted && currentMedia.current === targetId) {
          setOffset(usableOffset(data))
        }
      },
      () => {},
    )
    return () => controller.abort()
  }, [media.id, openState, inline])

  useEffect(() => {
    setQuery('')
    setVariant(null)
    setOffset(undefined)
    requestVersion.current += 1
    pluginAbort.current?.abort()
    pluginInterrupted.current = false
    setLocal({ phase: 'idle' })
    setPlugin(null)
    setDownloads({})
    setDownloadNotice(null)
    const term = media.title.trim() || media.title
    lastSearch.current = { query: term, allTitles: true }
    if (inline) void findReleases(term, true)
  }, [media.id, media.title])

  async function searchPlugin(searchQuery: string, allTitles: boolean): Promise<void> {
    pluginAbort.current?.abort()
    const controller = new AbortController()
    pluginAbort.current = controller
    const token = ++pluginRequest.current
    const live = () => pluginAbort.current === controller && !controller.signal.aborted
    const update = (change: (state: PluginState) => PluginState) =>
      setPlugin((state) => (state?.token === token ? change(state) : state))

    setPlugin({ token, episode: legacyEpisode, scope: null, items: [], outcomes: [], pending: true, error: null })
    const altTitles = allTitles
      ? (catalogIdentity(media).titles ?? []).filter((title) => title.toLowerCase() !== searchQuery.toLowerCase())
      : []
    const context: MagnetSearchContext = {
      episode: legacyEpisode,
      anilistId: media.id,
      altTitles,
      ...(media.bgmId === undefined ? {} : { bgmId: media.bgmId }),
      ...(media.year === undefined ? {} : { year: media.year }),
    }
    try {
      await streamPluginMagnets(searchQuery, context, (event) => {
        if (!live()) return
        if (event.event === 'scope') update((state) => ({ ...state, scope: event.scope }))
        else if (event.event === 'item') update((state) => ({ ...state, items: [...state.items, event.item] }))
        else if (event.event === 'outcome') update((state) => ({ ...state, outcomes: [...state.outcomes, event.outcome] }))
        else update((state) => ({ ...state, pending: false }))
      }, controller.signal)
    } catch (err) {
      if (!live()) return
      console.error('插件来源搜索失败', err)
      update((state) => ({ ...state, pending: false, error: errorText(err, '插件来源搜索失败') }))
      return
    }
    if (live()) update((state) => ({ ...state, pending: false }))
  }

  async function findReleases(searchQuery: string, allTitles: boolean): Promise<void> {
    lastSearch.current = { query: searchQuery, allTitles }
    const version = ++requestVersion.current
    pluginRequest.current += 1
    pluginAbort.current?.abort()
    pluginInterrupted.current = false
    setLocal({ phase: 'searching' })
    setPlugin(null)
    const variants = allTitles
      ? (catalogIdentity(media).titles ?? []).filter((title) => title.toLowerCase() !== searchQuery.toLowerCase())
      : []
    try {
      const [result, sources, settings] = await Promise.all([
        variants.length > 0 ? searchMagnets(searchQuery, { altTitles: variants }) : searchMagnets(searchQuery),
        fetchSources(),
        fetchSettings(),
      ])
      if (version !== requestVersion.current) return
      setLocal({
        phase: 'ready',
        query: searchQuery,
        allTitles,
        result,
        sources,
        engineDown: settings.torrent?.enabled !== true,
      })
    } catch (err) {
      if (version === requestVersion.current) {
        setLocal({
          phase: 'error',
          query: searchQuery,
          allTitles,
          message: errorText(err, '搜索磁力资源失败'),
        })
      }
      return
    }
    void searchPlugin(searchQuery, allTitles)
  }

  function pickVariant(kind: TitleVariantKind, value: string): void {
    if (variant === kind) {
      // 再点一次已选语言变体 -> 恢复默认全标题搜索
      setVariant(null)
      setQuery('')
      void findReleases(defaultSearchTerm, true)
      return
    }
    setVariant(kind)
    setQuery(value)
    void findReleases(value, false)
  }

  function submitSearch(): void {
    const term = query.trim()
    setVariant(null)
    if (!term) {
      void findReleases(defaultSearchTerm, true)
      return
    }
    void findReleases(term, false)
  }

  function retrySearch(): void {
    const target =
      local.phase === 'ready' || local.phase === 'error'
        ? { query: local.query, allTitles: local.allTitles }
        : lastSearch.current
    void findReleases(target.query, target.allTitles)
  }

  function retryPlugin(): void {
    if (local.phase === 'ready') void searchPlugin(local.query, local.allTitles)
    else retrySearch()
  }

  function open(): void {
    dialog.current?.showModal()
    setOpenState(true)
    onOpenChange?.(true)
    panelRef.current?.focus({ preventScroll: true })
    if (local.phase === 'idle') {
      void findReleases(defaultSearchTerm, true)
    } else if (pluginInterrupted.current && local.phase === 'ready') {
      pluginInterrupted.current = false
      void searchPlugin(local.query, local.allTitles)
    }
  }

  function close(): void {
    dialog.current?.close()
  }

  const season = seasonOfTitle(media.title)
  const extraKinds = extraKindsFor(media.format)

  function start(item: SearchItem, button: HTMLButtonElement): void {
    const locator = item.torrentUrl ? { torrentUrl: item.torrentUrl } : { magnet: item.magnet }
    const request: TorrentPlayRequest = {
      ...locator,
      title: item.title,
      ...playbackHints(item, extraKinds),
      ...(typeof item.fileIndex === 'number' ? { suggestedFileIndex: item.fileIndex } : {}),
      ...catalogIdentity(media),
    }
    torrent.play(request, item.title, () => {
      if (button.isConnected && !button.disabled && !button.closest('dialog:not([open])')) button.focus()
      else trigger.current?.focus()
    })
    dialog.current?.close()
  }

  function download(item: SearchItem): void {
    const key = releaseKey(item)
    const mediaId = media.id
    setDownloads((marks) => ({ ...marks, [key]: 'adding' }))
    const locator = item.torrentUrl ? { torrentUrl: item.torrentUrl } : { magnet: item.magnet }
    addDownload(locator, item.title).then(
      (task) => {
        if (mediaId !== currentMedia.current) return
        setDownloads((marks) => ({ ...marks, [key]: 'added' }))
        setDownloadNotice({
          tone: 'ok',
          text:
            task.state === 'done'
              ? `这条已经下载过了，在媒体库里：${item.title}`
              : `已加入下载：${item.title}。下完会自动出现在媒体库里。`,
        })
      },
      (err: unknown) => {
        console.error('加入下载失败', err)
        if (mediaId !== currentMedia.current) return
        setDownloads(({ [key]: _dropped, ...rest }) => rest)
        setDownloadNotice({ tone: 'err', text: errorText(err, '加入下载失败') })
      },
    )
  }

  const items = local.phase === 'ready' ? [...local.result.items, ...(plugin?.items ?? [])] : []
  const outcomes = local.phase === 'ready' ? [...local.result.sources, ...(plugin?.outcomes ?? [])] : []
  const sources = local.phase === 'ready' ? local.sources : EMPTY_SOURCES
  const engineDown = local.phase === 'ready' ? local.engineDown : false
  const toneStyle = magnetToneVars(media.posterTones?.hue ?? null) as CSSProperties

  const handleDialogKeyDown = (event: ReactKeyboardEvent<HTMLDialogElement>) => {
    if (event.key !== 'Escape') return
    if (isComposing(event)) {
      event.preventDefault()
      event.stopPropagation()
      return
    }
    event.preventDefault()
    close()
  }

  const handleDialogPointerDown = (event: ReactPointerEvent<HTMLDialogElement>) => {
    if (event.target === scrimRef.current) {
      downOnBackdrop.current = true
      return
    }
    if (dialog.current && isBackdropEvent(dialog.current, event)) {
      downOnBackdrop.current = true
      return
    }
    downOnBackdrop.current = false
  }

  const handleDialogClick = (event: ReactMouseEvent<HTMLDialogElement>) => {
    const onScrim = event.target === scrimRef.current
    const onDialogBackdrop = dialog.current !== null && isBackdropEvent(dialog.current, event)
    if (downOnBackdrop.current && (onScrim || onDialogBackdrop)) {
      close()
    }
    downOnBackdrop.current = false
  }

  const resultsView = (
    <TorrentReleaseResults
      key={media.id}
      media={media}
      headingId={headingId}
      kickerId={kickerId}
      items={items}
      outcomes={outcomes}
      sources={sources}
      engineDown={engineDown}
      pluginPending={plugin?.pending ?? false}
      pluginError={plugin?.error ?? null}
      busy={torrent.busy}
      mediaId={media.id}
      {...(season === undefined ? {} : { wantedSeason: season })}
      searchQuery={query}
      onSearchQueryChange={setQuery}
      onSubmitSearch={submitSearch}
      activeVariant={variant}
      onPickVariant={pickVariant}
      searching={local.phase === 'searching'}
      searchError={local.phase === 'error' ? local.message : null}
      onRetrySearch={retrySearch}
      onRetryPlugin={retryPlugin}
      onClose={inline ? undefined : close}
      episodeOffset={offset}
      pluginScope={plugin?.scope ?? null}
      pluginEpisode={plugin?.episode}
      downloadNotice={downloadNotice}
      onPlay={start}
      onDownload={download}
      downloads={downloads}
    />
  )

  if (inline) {
    return (
      <div className={s.root} data-inline="true" style={toneStyle}>
        <div ref={panelRef} className={s.panel}>
          {resultsView}
        </div>
      </div>
    )
  }

  return (
    <>
      {!drawer && (
        <button
          type="button"
          className="discover-card-play discover-card-torrent"
          ref={trigger}
          aria-label={`按字幕组查找磁力：${media.title}`}
          onClick={open}
        >
          <Icon name="download" size={18} />
          字幕组
        </button>
      )}
      {drawer && (
        <button
          type="button"
          className="hero-btn hero-btn--light"
          ref={trigger}
          aria-haspopup="dialog"
          onClick={open}
        >
          <Icon name="download" size={16} />
          磁力<span className="visually-hidden">：按字幕组查找这部作品的发布</span>
        </button>
      )}
      <dialog
        ref={dialog}
        className={s.root}
        style={toneStyle}
        aria-labelledby={`${kickerId} ${headingId}`}
        onKeyDown={handleDialogKeyDown}
        onCancel={(event) => {
          if (event.defaultPrevented) return
        }}
        onClose={() => {
          requestVersion.current += 1
          pluginAbort.current?.abort()
          setLocal((state) => (state.phase === 'searching' ? { phase: 'idle' } : state))
          setPlugin((state) => {
            if (state?.pending) {
              pluginInterrupted.current = true
              return { ...state, pending: false }
            }
            return state
          })
          setOpenState(false)
          trigger.current?.focus()
          onOpenChange?.(false)
        }}
        onPointerDown={handleDialogPointerDown}
        onClick={handleDialogClick}
      >
        <div ref={scrimRef} className={s.scrim} aria-hidden="true" />
        <div
          ref={panelRef}
          className={s.panel}
          tabIndex={-1}
          onPointerDown={() => {
            downOnBackdrop.current = false
          }}
        >
          <div className={s.grab} aria-hidden="true" />
          {resultsView}
        </div>
      </dialog>
    </>
  )
}
