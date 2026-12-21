import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react'
import { copyText } from '../../lib/clipboard'
import type { SearchItem, SourceOutcome, SourcesData } from '../../lib/endpoints'
import { parsePublished } from '../../lib/format'
import { preventComposingSubmit } from '../../lib/ime'
import { RouteLink } from '../catalog/RouteLink'
import { releaseChineseScore } from './chineseSubtitles'
import { CloseIcon, SearchIcon } from './magnetIcons'
import MagnetFansubStrip from './MagnetFansubStrip'
import {
  episodeBadgeText,
  fansubCells,
  releaseKey as modelReleaseKey,
  SOURCE_LABELS,
  SUB_FILTERS,
  subTagText,
  titleVariants,
  toMagnetRows,
  visibleRows,
  type MagnetRow,
  type SubFilter,
  type TitleVariantKind,
} from './magnetModel'
import s from './MagnetPanel.module.css'
import MagnetReleaseRow, { type CopyState } from './MagnetReleaseRow'
import { MediaArtwork } from './MediaArtwork'
import { isBatchRelease } from './releaseEpisodes'
import type { MediaSummary } from './types'
import { BATCH_SIZE, useBatchedRows } from './useBatchedRows'

const UNGROUPED = '未分类'
const COPIED_MS = 2000
const SOFT_WAIT_MS = 1500
const STAGGER_MS = 22
const STAGGER_ROWS = 12
const SKELETON_ROWS = 6
const SEARCHED_SOURCES = ['dmhy', 'garden', 'nyaa', 'mikan'] as const

const SUB_LABEL: Record<SubFilter, string> = {
  all: '全部',
  simp: '简体',
  trad: '繁体',
  both: '简繁',
}

const VARIANT_LABEL: Record<TitleVariantKind, string> = {
  chinese: '中文',
  romaji: 'Romaji',
  english: 'English',
  native: '日本語',
}

function fansubMemoryKey(mediaId: number): string {
  return `nagare:fansub:${mediaId}`
}

/** 保留旧导出以兼容现有引用。 */
export function rememberedFansub(mediaId: number): string | null {
  try {
    return localStorage.getItem(fansubMemoryKey(mediaId))
  } catch {
    return null
  }
}

export const releaseKey = modelReleaseKey

interface FansubGroup {
  name: string
  items: SearchItem[]
}

const LEGACY_SOURCE_SCORE = new Map([
  ['tosho', 6],
  ['garden', 5],
  ['acg', 4],
  ['nyaa', 3],
  ['dmhy', 2],
  ['mikan', 1],
])

function legacySourceScore(item: SearchItem): number {
  return LEGACY_SOURCE_SCORE.get(item.source.replace(/^plugin:/, '')) ?? 0
}

function legacyBetterRelease(candidate: SearchItem, incumbent: SearchItem): boolean {
  const a = typeof candidate.seeders === 'number' ? candidate.seeders : null
  const b = typeof incumbent.seeders === 'number' ? incumbent.seeders : null
  if (a !== null && b !== null && a !== b) return a > b
  if ((a === null) !== (b === null)) return a !== null
  return legacySourceScore(candidate) > legacySourceScore(incumbent)
}

function legacyReleaseBucket(item: SearchItem): number {
  if (isBatchRelease(item)) return 0
  if (typeof item.episode !== 'number') return 3
  return item.kind === undefined || item.kind === 'main' || item.kind === 'movie' ? 1 : 2
}

/** 保留旧导出以兼容现有引用。 */
export function groupByFansub(
  items: SearchItem[],
  remembered: string | null,
  wantedSeason?: number,
): FansubGroup[] {
  const byName = new Map<string, FansubGroup>()
  const seen = new Map<string, number>()
  const deduped: SearchItem[] = []
  for (const item of items) {
    const key = releaseKey(item)
    const index = seen.get(key)
    if (index === undefined) {
      seen.set(key, deduped.length)
      deduped.push(item)
      continue
    }
    const existing = deduped[index]!
    if (legacyBetterRelease(item, existing)) {
      deduped[index] = {
        ...item,
        group: existing.group ?? item.group,
        fileIndex: item.fileIndex ?? existing.fileIndex,
      }
    }
  }
  for (const item of deduped) {
    const name = item.group?.trim() || item.fansub?.trim() || UNGROUPED
    const group = byName.get(name) ?? { name, items: [] }
    group.items.push(item)
    byName.set(name, group)
  }
  const seeders = (item: SearchItem) => (typeof item.seeders === 'number' ? item.seeders : -1)
  const currentSeason = (item: SearchItem) => wantedSeason !== undefined && (item.season ?? 1) === wantedSeason
  const episode = (item: SearchItem) => (typeof item.episode === 'number' ? item.episode : 0)
  const chinese = new Map(deduped.map((item) => [item, releaseChineseScore(item)]))
  const chineseOf = (item: SearchItem) => chinese.get(item) ?? 1
  for (const group of byName.values()) {
    group.items.sort(
      (a, b) =>
        Number(currentSeason(b)) - Number(currentSeason(a)) ||
        legacyReleaseBucket(a) - legacyReleaseBucket(b) ||
        episode(a) - episode(b) ||
        chineseOf(b) - chineseOf(a) ||
        seeders(b) - seeders(a) ||
        (Date.parse(b.date ?? '') || 0) - (Date.parse(a.date ?? '') || 0),
    )
  }
  const hasChinese = (group: FansubGroup) => group.items.some((item) => chineseOf(item) === 2)
  return [...byName.values()].sort(
    (a, b) =>
      Number(b.name === remembered) - Number(a.name === remembered) ||
      Number(hasChinese(b)) - Number(hasChinese(a)) ||
      b.items.length - a.items.length ||
      a.name.localeCompare(b.name, 'zh'),
  )
}

/** 保留旧导出以兼容现有引用。 */
export function publishedLabel(date: string | null | undefined): string | null {
  const ms = date == null ? null : parsePublished(date)
  if (ms === null) return null
  const d = new Date(ms)
  const label = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}`
  return Date.now() - ms > 2 * 365 * 24 * 3600 * 1000 ? `${label} 发布（较旧，可能无人做种）` : `${label} 发布`
}

export interface ReleaseResultsProps {
  items: SearchItem[]
  outcomes: SourceOutcome[]
  sources: SourcesData
  engineDown: boolean
  pluginPending: boolean
  /** 插件来源搜索中断的原因；null 表示没有出错 */
  pluginError: string | null
  busy: boolean
  mediaId: number
  /** 目录作品的季数；说不准时缺省 */
  wantedSeason?: number
  onRetryPlugin: () => void
  onPlay: (item: SearchItem, button: HTMLButtonElement) => void
  onDownload?: (item: SearchItem) => void
  downloads?: Readonly<Record<string, 'adding' | 'added'>>
  /** 对齐 animego MagnetPanel 的头部与搜索状态 */
  media?: MediaSummary
  headingId?: string
  kickerId?: string
  searchQuery?: string
  onSearchQueryChange?: (value: string) => void
  onSubmitSearch?: () => void
  activeVariant?: TitleVariantKind | null
  onPickVariant?: (kind: TitleVariantKind, value: string) => void
  searching?: boolean
  searchError?: string | null
  onRetrySearch?: () => void
  onClose?: () => void
  episodeOffset?: number
  pluginScope?: 'all' | 'episode' | null
  pluginEpisode?: number
  downloadNotice?: { tone: 'ok' | 'err'; text: string } | null
}

/**
 * 磁力抽屉核心视图（顶部固定头/搜索/语言切换/字幕组横条/字幕筛选 + 底部可滚动发布列表）。
 */
export function TorrentReleaseResults(props: ReleaseResultsProps) {
  const {
    items,
    outcomes,
    sources,
    engineDown,
    pluginPending,
    pluginError,
    busy,
    media,
    headingId: headingIdProp,
    kickerId: kickerIdProp,
    searchQuery = '',
    onSearchQueryChange,
    onSubmitSearch,
    activeVariant = null,
    onPickVariant,
    searching = false,
    searchError = null,
    onRetrySearch,
    onRetryPlugin,
    onClose,
    episodeOffset,
    pluginScope = null,
    pluginEpisode,
    downloadNotice = null,
    onPlay,
    onDownload,
    downloads,
  } = props

  const fallbackHeadingId = useId()
  const fallbackKickerId = useId()
  const headingId = headingIdProp ?? fallbackHeadingId
  const kickerId = kickerIdProp ?? fallbackKickerId

  const [subFilter, setSubFilter] = useState<SubFilter>('all')
  const [fansub, setFansub] = useState<string | null>(null)
  const [copied, setCopied] = useState<{ key: string; ok: boolean } | null>(null)
  const [softWaitElapsed, setSoftWaitElapsed] = useState(false)

  const bodyRef = useRef<HTMLDivElement | null>(null)
  const endRef = useRef<HTMLDivElement | null>(null)
  const copiedTimer = useRef<number | undefined>(undefined)

  useEffect(() => () => window.clearTimeout(copiedTimer.current), [])

  const rows = useMemo(() => toMagnetRows(items), [items])
  const stillSearching = searching || pluginPending

  // 软等待窗口：从搜索开始计 1.5 秒；1.5 秒内全部源回来则一次切入，超过 1.5 秒只要
  // 已拿到快源结果（如 AniBT / Anime Garden）就立刻展示，慢源后续静默合并。
  useEffect(() => {
    if (!stillSearching) {
      setSoftWaitElapsed(false)
      return
    }
    setSoftWaitElapsed(false)
    const timer = window.setTimeout(() => setSoftWaitElapsed(true), SOFT_WAIT_MS)
    return () => window.clearTimeout(timer)
  }, [stillSearching])

  const unconfigured =
    !searching &&
    !searchError &&
    !pluginPending &&
    pluginError === null &&
    rows.length === 0 &&
    sources.sources.length === 0 &&
    outcomes.length === 0

  const isInitialLoading = !unconfigured && stillSearching && !(softWaitElapsed && rows.length > 0)

  const displayRows = isInitialLoading ? [] : rows
  const cells = useMemo(() => fansubCells(displayRows, subFilter, fansub), [displayRows, subFilter, fansub])
  const shown = useMemo(() => visibleRows(displayRows, subFilter, fansub), [displayRows, subFilter, fansub])

  const { limit, more } = useBatchedRows(
    shown.length,
    `${subFilter}|${fansub ?? '\u0000'}`,
    bodyRef,
    endRef,
  )

  const variants = useMemo(() => (media ? titleVariants(media) : []), [media])
  const sourceNames = useMemo(
    () => new Map(sources.sources.map((source) => [source.id, source.name])),
    [sources.sources],
  )

  const scrollListToTop = () => {
    if (bodyRef.current) bodyRef.current.scrollTop = 0
  }

  const pickSub = (next: SubFilter) => {
    setSubFilter(next)
    scrollListToTop()
  }

  const pickFansub = (next: string | null) => {
    setFansub(next)
    scrollListToTop()
  }

  const clearFilters = () => {
    setSubFilter('all')
    setFansub(null)
    scrollListToTop()
  }

  const handleVariantClick = (kind: TitleVariantKind, value: string) => {
    setFansub(null)
    scrollListToTop()
    onPickVariant?.(kind, value)
  }

  const handleSearchSubmit = () => {
    setFansub(null)
    scrollListToTop()
    onSubmitSearch?.()
  }

  const onCopy = useCallback(async (row: MagnetRow) => {
    const ok = await copyText(row.item.magnet)
    setCopied({ key: row.key, ok })
    window.clearTimeout(copiedTimer.current)
    copiedTimer.current = window.setTimeout(() => setCopied(null), COPIED_MS)
  }, [])

  const copyStateOf = (row: MagnetRow): CopyState =>
    copied?.key !== row.key ? 'idle' : copied.ok ? 'done' : 'failed'

  const sourceLabel = (row: MagnetRow): string =>
    SOURCE_LABELS[row.sourceId] ??
    sourceNames.get(row.item.source) ??
    sourceNames.get(row.sourceId) ??
    (row.item.provider?.trim() || row.sourceId)

  // 只在整轮搜索结束且 0 条时才报整块错误；单边或单源失败而其余源有结果时静默容忍。
  const allOutcomesFailed =
    !searching &&
    !pluginPending &&
    rows.length === 0 &&
    outcomes.length > 0 &&
    outcomes.every((o) => o.state === 'failed' || o.state === 'dead')

  const fullFailure = isInitialLoading
    ? null
    : rows.length === 0 && searchError
      ? { message: searchError, retry: onRetrySearch ?? onRetryPlugin }
      : rows.length === 0 && pluginError !== null
        ? { message: pluginError, retry: onRetryPlugin }
        : allOutcomesFailed
          ? { message: '搜索失败，请稍后重试', retry: onRetrySearch ?? onRetryPlugin }
          : null

  const filtered = subFilter !== 'all' || fansub !== null
  const showCount = !isInitialLoading && fullFailure === null && !unconfigured
  const placeholder = media?.title || media?.titleRomaji || '输入番剧名称或关键字'

  const noticeClass =
    downloadNotice?.tone === 'ok' ? `${s.notice} ${s.noticeOk}` : `${s.notice} ${s.noticeErr}`

  let statusText = ''
  if (isInitialLoading) statusText = '正在搜索磁力资源…'
  else if (fullFailure) statusText = fullFailure.message
  else if (copied) statusText = copied.ok ? '已复制磁力' : '复制失败'
  else if (unconfigured) statusText = '尚未配置资源源'
  else statusText = shown.length === 0 ? '未找到相关资源' : `磁力资源 ${shown.length} / ${rows.length} 条`

  let bodyContent
  if (isInitialLoading) {
    bodyContent = (
      <>
        <div className={s.srcs} aria-hidden="true">
          {SEARCHED_SOURCES.map((src) => (
            <span key={src} className={s.src}>
              <i className={s.spinner} />
              {SOURCE_LABELS[src]}
            </span>
          ))}
        </div>
        <div className={s.list} aria-hidden="true">
          {Array.from({ length: SKELETON_ROWS }, (_, i) => (
            <div key={i} className={s.sk} />
          ))}
        </div>
      </>
    )
  } else if (fullFailure) {
    bodyContent = (
      <div className={s.empty} role="alert">
        {fullFailure.message}
        <button type="button" className={s.chip} onClick={fullFailure.retry}>
          重试
        </button>
      </div>
    )
  } else if (unconfigured) {
    bodyContent = (
      <div className={s.empty}>
        尚未配置资源源：启用本地来源插件（Nagare Source）或添加规则仓库。
        <RouteLink className={s.emptyLink} to="/settings#sources">
          去设置
        </RouteLink>
      </div>
    )
  } else if (shown.length === 0) {
    bodyContent = (
      <div className={s.empty}>
        {filtered ? '没有符合筛选条件的资源' : '未找到相关资源'}
        <button
          type="button"
          className={s.chip}
          onClick={filtered ? clearFilters : onRetrySearch ?? onRetryPlugin}
        >
          {filtered ? '清空筛选' : '重试'}
        </button>
      </div>
    )
  } else {
    bodyContent = (
      <>
        <div className={s.list} role="list" aria-label="磁力资源列表">
          {shown.slice(0, limit).map((row, i) => (
            <MagnetReleaseRow
              key={row.key}
              row={row}
              index={i}
              stagger={Math.min(i % BATCH_SIZE, STAGGER_ROWS) * STAGGER_MS}
              badge={episodeBadgeText(row, media?.episodes ?? null, episodeOffset)}
              subTag={subTagText(row.facts)}
              sourceName={sourceLabel(row)}
              engineDown={engineDown}
              busy={busy}
              downloadState={downloads?.[row.key]}
              copyState={copyStateOf(row)}
              onPlay={onPlay}
              onDownload={onDownload}
              onCopy={onCopy}
            />
          ))}
        </div>
        {limit < shown.length ? (
          <button type="button" className={s.more} onClick={more}>
            显示更多
            <span>还有 {shown.length - limit} 条</span>
          </button>
        ) : null}
        <div ref={endRef} aria-hidden="true" />
      </>
    )
  }

  return (
    <>
      <div className={s.top}>
        <div className={s.head}>
          <span className={s.cover}>
            {media?.cover ? <MediaArtwork src={media.cover} title={media.title} eager /> : null}
          </span>
          <div className={s.htext}>
            <span id={kickerId} className={s.srOnly}>
              磁力资源
            </span>
            <h2 id={headingId} className={s.h1}>
              {media?.title ?? '磁力资源'}
            </h2>
            <div className={s.count}>
              磁力资源
              {showCount ? (
                <>
                  {' '}
                  <b>{shown.length}</b> / {rows.length} 条{stillSearching ? ' · 同步更多源…' : ''}
                </>
              ) : null}
            </div>
          </div>
          {onClose ? (
            <button type="button" className={s.close} aria-label="关闭" onClick={onClose}>
              <CloseIcon />
            </button>
          ) : null}
        </div>

        <form
          className={s.search}
          role="search"
          onSubmit={(event) => {
            event.preventDefault()
            handleSearchSubmit()
          }}
        >
          <SearchIcon />
          <input
            type="search"
            value={searchQuery}
            placeholder={placeholder}
            aria-label="搜索磁力"
            enterKeyHint="search"
            spellCheck={false}
            onKeyDown={preventComposingSubmit}
            onChange={(event) => onSearchQueryChange?.(event.target.value)}
          />
          <button type="submit" className={s.go}>
            搜索
          </button>
        </form>

        {variants.length > 1 ? (
          <div className={s.hscroll}>
            <div className={s.vars} role="group" aria-label="按标题语言搜索">
              {variants.map((v) => (
                <button
                  key={v.kind}
                  type="button"
                  className={s.var}
                  aria-pressed={activeVariant === v.kind}
                  title={v.value}
                  onClick={() => handleVariantClick(v.kind, v.value)}
                >
                  {VARIANT_LABEL[v.kind]}
                </button>
              ))}
            </div>
          </div>
        ) : null}

        <MagnetFansubStrip
          cells={cells}
          selected={fansub}
          pending={isInitialLoading}
          onPick={pickFansub}
        />

        <div className={s.filters} role="group" aria-label="字幕语言">
          {SUB_FILTERS.map((f) => (
            <button
              key={f}
              type="button"
              className={s.chip}
              aria-pressed={subFilter === f}
              onClick={() => pickSub(f)}
            >
              {SUB_LABEL[f]}
            </button>
          ))}
        </div>
      </div>

      <div ref={bodyRef} className={s.body}>
        <p className={s.srOnly} role="status">
          {statusText}
        </p>
        {engineDown || downloadNotice || pluginScope === 'episode' ? (
          <div className={s.notices}>
            {engineDown ? (
              <p className={`${s.notice} ${s.noticeErr}`} role="alert">
                磁力引擎不可用。
                <RouteLink className={s.noticeLink} to="/settings#torrent">
                  查看设置
                </RouteLink>
              </p>
            ) : null}
            {downloadNotice ? (
              <p className={noticeClass} role="status">
                {downloadNotice.text}{' '}
                <RouteLink className={s.noticeLink} to="/torrents">
                  查看下载
                </RouteLink>
              </p>
            ) : null}
            {pluginScope === 'episode' ? (
              <p className={s.notice} role="status">
                当前的 Nagare Source 只会按集号搜索，插件来源只列出了第 {pluginEpisode} 集的发布；升级插件后可列出整部作品。
              </p>
            ) : null}
          </div>
        ) : null}
        {bodyContent}
      </div>
    </>
  )
}
