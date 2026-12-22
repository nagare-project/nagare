import type { SearchItem } from '../../lib/endpoints'
import { isBatchRelease } from './releaseEpisodes'
import type { MediaSummary } from './types'

/**
 * Pure data, parsing, deduplication, grouping, and tone helpers for the magnet drawer.
 * No React, DOM, or clock dependencies (except viewer timezone when formatting release dates).
 */

/** One episode, or a release covering many. Null when the title does not say. */
export type ReleaseEpisode = { kind: 'single'; n: number } | { kind: 'batch' } | null

/** Which Chinese script the subtitles are in. */
export type SubtitleScript = 'simp' | 'trad' | 'both'

/** Whether subtitles are burned in (内嵌) or carried as a track (内封). */
export type SubtitleEmbed = 'hard' | 'soft'

export interface ReleaseFacts {
  episode: ReleaseEpisode
  resolution: '2160P' | '1080P' | '720P' | null
  script: SubtitleScript | null
  embed: SubtitleEmbed | null
  codec: 'HEVC' | 'AV1' | 'AVC' | null
  source: 'WEB' | 'BDRip' | null
}

// ── Release title parsing (ported from animego/next-app/src/lib/magnet/release.ts) ──

/** Words that name a multi-episode release outright. */
const BATCH_WORD = /batch|合集|全集|全\s*\d{1,3}\s*[话話集]|\bcomplete\b/i

/**
 * An episode range such as `01-12`, `[1~24]`, `67-77`, `总第67~85`. Both ends
 * are at most three digits and not glued to more digits, which keeps years
 * (`2025-2026`) out; `isRange` turns away non-range look-alikes.
 */
const EPISODE_RANGE = /(?:^|[^\d.])(\d{1,3})\s*[-~～]\s*(\d{1,3})(?![\d.])/g

/** Calendar dates ("2026-10-04", "2026.10.04") would otherwise read as ranges or episodes. */
const DATE_TOKEN = /\d{4}[-./]\d{1,2}[-./]\d{1,2}/g

/** A number that ends a season or title marker: "S2", "Season 3", "Part 2", "No. 8". */
const MARKER_BEFORE = /(?:\bS|season\s*|part\s*|no\.\s*)$/i

/** An opening bracket right before the first number: "[1 - 12]", "(01 ~ 13)". */
const BRACKET_BEFORE = /[[【(（]\s*$/

/** A Blu-ray release; without an episode number it is the whole season. */
const BLU_RAY = /BDRip|BD-?Remux|Blu-?ray|\bBD\b|\bBD\d{3,4}/i

function isRange(title: string): boolean {
  for (const m of title.matchAll(EPISODE_RANGE)) {
    const [whole, from, to] = m
    if (Number.parseInt(to, 10) <= Number.parseInt(from, 10)) continue
    const fromAt = whole.indexOf(from)
    const before = title.slice(0, (m.index ?? 0) + fromAt)
    if (MARKER_BEFORE.test(before)) continue
    const dash = whole.slice(fromAt + from.length, whole.length - to.length)
    const spaced = /^\s+\S\s+$/.test(dash)
    if (spaced && !/^0\d/.test(from) && !BRACKET_BEFORE.test(before)) continue
    return true
  }
  return false
}

/**
 * Single-episode spellings, most specific first. `(?!\.\d)` turns away recaps
 * like `- 12.5` so they read as unstated.
 */
const SINGLE_EPISODE: readonly RegExp[] = [
  /\bS\d{1,2}E(\d{1,3})(?![\d.])/i,
  /\s-\s(\d{1,3})(?!\.\d)(?:v\d)?(?=$|[\s[(（【.])/,
  /第\s*(\d{1,3})\s*[话話集]/,
  /[[【](\d{1,3})(?!\.\d)(?:v\d)?(?:\s*(?:END|FIN|完))?[\]】]/i,
  /[[【](\d{1,3})\s*-\s*[总總]第\s*\d{1,4}[\]】]/,
  /\bEP?\.?\s?(\d{1,3})(?!\.\d)(?:v\d)?\b/i,
  /\s(\d{2,3})(?!\.\d)(?:v\d)?\s*[[(（【]/,
]

function singleEpisode(title: string): number | null {
  for (const re of SINGLE_EPISODE) {
    const m = re.exec(title)
    if (!m) continue
    const n = Number.parseInt(m[1], 10)
    if (n > 0) return n
  }
  return null
}

/** Parse the episode number or batch marker from a release title. */
export function parseEpisode(title: string): ReleaseEpisode {
  const text = title.replace(DATE_TOKEN, ' ')
  if (BATCH_WORD.test(text) || isRange(text)) return { kind: 'batch' }
  const n = singleEpisode(text)
  if (n !== null) return { kind: 'single', n }
  if (BLU_RAY.test(text)) return { kind: 'batch' }
  return null
}

export function parseResolution(title: string): ReleaseFacts['resolution'] {
  if (/2160[pP]|\b4K\b|3840\s*[x×]\s*2160/i.test(title)) return '2160P'
  if (/1080[pPiI]|1920\s*[x×]\s*1080/.test(title)) return '1080P'
  if (/720[pP]|1280\s*[x×]\s*720/.test(title)) return '720P'
  return null
}

export function parseCodec(title: string): ReleaseFacts['codec'] {
  if (/HEVC|[xX]\.?265|H\.?265/i.test(title)) return 'HEVC'
  if (/\bAV1\b/i.test(title)) return 'AV1'
  if (/\bAVC\b|[xX]\.?264|H\.?264/i.test(title)) return 'AVC'
  return null
}

export function parseSource(title: string): ReleaseFacts['source'] {
  if (BLU_RAY.test(title)) return 'BDRip'
  if (/WEB[-\s]?DL|WEB[-\s]?Rip|\bWEB\b|\bCR\b|Baha|B-Global|\bNF\b|AMZN|ViuTV|IQIYI/i.test(title)) {
    return 'WEB'
  }
  return null
}

/** Both scripts named together: 简繁, CHS&CHT, GB&BIG5 and the reverse orders. */
const BOTH_SCRIPTS =
  /简繁|簡繁|繁简|繁簡|(?:CHS|GB)\s*[&+＆/／_、]\s*(?:CHT|BIG5)|(?:CHT|BIG5)\s*[&+＆/／_、]\s*(?:CHS|GB)/i

const SIMP_TAG = /(^|[^A-Za-z0-9])(CHS|GB|SC)(?![A-Za-z0-9])/gi
const TRAD_TAG = /(^|[^A-Za-z0-9])(CHT|BIG5|TC)(?![A-Za-z0-9])/gi
const SIZE_BEFORE = /\d\s*$/

function hasScriptTag(title: string, tag: RegExp): boolean {
  for (const m of title.matchAll(tag)) {
    const before = title.slice(0, (m.index ?? 0) + m[1].length)
    // "1.2 GB" / "700GB" is a file size, not Simplified Chinese.
    if (m[2].toUpperCase() === 'GB' && SIZE_BEFORE.test(before)) continue
    return true
  }
  return false
}

export function parseScript(title: string): SubtitleScript | null {
  if (BOTH_SCRIPTS.test(title)) return 'both'
  const simp = /简|簡体|簡體/.test(title) || hasScriptTag(title, SIMP_TAG)
  const trad = /繁/.test(title) || hasScriptTag(title, TRAD_TAG)
  if (simp && trad) return 'both'
  if (simp) return 'simp'
  if (trad) return 'trad'
  return null
}

export function parseEmbed(title: string): SubtitleEmbed | null {
  if (/内封|內封/.test(title)) return 'soft'
  if (/内嵌|內嵌/.test(title)) return 'hard'
  return null
}

/** Extract all structured release facts from a release title. */
export function parseReleaseFacts(title: string): ReleaseFacts {
  return {
    episode: parseEpisode(title),
    resolution: parseResolution(title),
    script: parseScript(title),
    embed: parseEmbed(title),
    codec: parseCodec(title),
    source: parseSource(title),
  }
}

// ── Fansub cleaning and title stripping ──

/** Zero-width characters some feeds leave in group names ("7³ACG\u200b"). */
const ZERO_WIDTH = /[\u200b-\u200d\u2060\ufeff]/g

/** Strip zero-width marks and surrounding whitespace from a group name. */
export function cleanFansub(fansub: string | null | undefined): string {
  return (fansub ?? '').replace(ZERO_WIDTH, '').trim()
}

const LEADING_BRACKET = /^\s*[[【]([^\]】]{1,60})[\]】]\s*/

/**
 * Strip the leading `[Group]` / `【Group】` prefix when it matches `fansub` exactly.
 * Keeps brackets that carry a different/combined group or non-group metadata.
 */
export function titleWithoutGroup(rawTitle: string, fansub: string): string {
  if (!fansub) return rawTitle
  const m = LEADING_BRACKET.exec(rawTitle)
  if (!m || cleanFansub(m[1]) !== fansub) return rawTitle
  const rest = rawTitle.slice(m[0].length).trim()
  return rest || rawTitle
}

// ── Date and size formatting ──

const ZONELESS_ISO = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?$/
const DATE_ONLY = /^\d{4}-\d{2}-\d{2}$/
const MIKAN_ZONE = '+08:00'

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

function parseDateMs(raw: string | null | undefined): number {
  if (!raw) return 0
  const text = raw.trim()
  if (!text) return 0
  const normalized = ZONELESS_ISO.test(text)
    ? `${text}${MIKAN_ZONE}`
    : DATE_ONLY.test(text)
      ? `${text}T00:00:00`
      : text
  const ms = Date.parse(normalized)
  return Number.isNaN(ms) ? 0 : ms
}

/** Format RFC 3339, RFC 1123, date-only, or Mikan zoneless ISO strings as local `YYYY-MM-DD`, or `""`. */
export function formatReleaseDate(iso: string | null | undefined): string {
  if (!iso) return ''
  const text = iso.trim()
  if (!text) return ''
  if (DATE_ONLY.test(text)) return text
  const parsed = new Date(ZONELESS_ISO.test(text) ? `${text}${MIKAN_ZONE}` : text)
  if (Number.isNaN(parsed.getTime())) return ''
  return `${parsed.getFullYear()}-${pad2(parsed.getMonth() + 1)}-${pad2(parsed.getDate())}`
}

const SIZE_PATTERN = /^\s*([\d.]+)\s*([KMGT]i?B|B)\s*$/i

/** Format a release size (normalizing GiB/MiB -> GB/MB); returns `""` for `0 KB` or unusable inputs. */
export function formatSize(size: string | null | undefined): string {
  if (!size) return ''
  const m = SIZE_PATTERN.exec(size)
  if (!m) return ''
  const value = Number.parseFloat(m[1])
  const unit = m[2].toUpperCase().replace('IB', 'B')
  if (!Number.isFinite(value) || value <= 0 || unit === 'B') return ''
  return `${m[1]} ${unit}`
}

// ── Deduplication and index ordering ──

export const SOURCE_SCORE: ReadonlyMap<string, number> = new Map([
  ['tosho', 6],
  ['garden', 5],
  ['anibt', 5],
  ['acg', 4],
  ['nyaa', 3],
  ['dmhy', 2],
  ['mikan', 1],
])

export const SOURCE_LABELS: Readonly<Record<string, string>> = {
  dmhy: '动漫花园',
  garden: 'Anime Garden',
  anibt: 'AniBT',
  nyaa: 'Nyaa',
  mikan: '蜜柑',
  acg: 'ACG.RIP',
  tosho: 'AnimeTosho',
}

function sourceIdOf(source: string): string {
  return source.replace(/^plugin:/, '')
}

function sourceScore(item: Pick<SearchItem, 'source'>): number {
  return SOURCE_SCORE.get(sourceIdOf(item.source)) ?? 0
}

function releaseHash(item: SearchItem): string | null {
  const hash =
    item.infohash?.trim().toLowerCase() ||
    /btih:([0-9a-z]{32,40})/i.exec(item.magnet)?.[1]?.toLowerCase()
  return hash || null
}

function normalizedTitleKey(title: string): string {
  return title.trim().replace(/\s+/g, ' ').toLowerCase()
}

/** Stable deduplication and React key derived from infohash, btih magnet hash, or fallback URL/title. */
export function releaseKey(item: SearchItem): string {
  return releaseHash(item) || (item.torrentUrl || item.magnet || item.title).toLowerCase()
}

function betterRelease(candidate: SearchItem, incumbent: SearchItem): boolean {
  const a = typeof candidate.seeders === 'number' && Number.isFinite(candidate.seeders) ? candidate.seeders : null
  const b = typeof incumbent.seeders === 'number' && Number.isFinite(incumbent.seeders) ? incumbent.seeders : null
  if (a !== null && b !== null && a !== b) return a > b
  if ((a === null) !== (b === null)) return a !== null
  const aHasHash = releaseHash(candidate) !== null
  const bHasHash = releaseHash(incumbent) !== null
  if (aHasHash !== bHasHash) return aHasHash
  return sourceScore(candidate) > sourceScore(incumbent)
}

function nonEmpty(value: string | null | undefined): string | undefined {
  if (value == null) return undefined
  return value.trim() ? value : undefined
}

function mergeRelease(winner: SearchItem, loser: SearchItem): SearchItem {
  const merged: SearchItem = {
    ...winner,
    fansub: nonEmpty(winner.fansub) ?? nonEmpty(loser.fansub) ?? winner.fansub ?? loser.fansub ?? null,
  }
  const group = nonEmpty(winner.group) ?? nonEmpty(loser.group)
  if (group !== undefined) merged.group = group
  const fileIndex = winner.fileIndex ?? loser.fileIndex
  if (fileIndex !== undefined) merged.fileIndex = fileIndex
  const torrentUrl = nonEmpty(winner.torrentUrl) ?? nonEmpty(loser.torrentUrl)
  if (torrentUrl !== undefined) merged.torrentUrl = torrentUrl
  return merged
}

/**
 * Fold duplicate releases by infohash/magnet using `seeders desc -> has seeders -> has hash -> SOURCE_SCORE`,
 * falling back to exact normalized title matching when at least one side lacks an infohash (e.g. ACG.RIP
 * torrent-only entries), while never merging two releases that carry distinct infohashes.
 */
export function dedupeReleases(items: readonly SearchItem[]): SearchItem[] {
  const byKey = new Map<string, number>()
  const byTitle = new Map<string, number>()
  const deduped: SearchItem[] = []
  for (const item of items) {
    const hash = releaseHash(item)
    const key = releaseKey(item)
    const titleKey = normalizedTitleKey(item.title)

    let index = byKey.get(key)
    if (index === undefined && titleKey !== '') {
      const candidateIndex = byTitle.get(titleKey)
      if (candidateIndex !== undefined) {
        const existingHash = releaseHash(deduped[candidateIndex]!)
        if (hash === null || existingHash === null) {
          index = candidateIndex
        }
      }
    }

    if (index === undefined) {
      const nextIndex = deduped.length
      byKey.set(key, nextIndex)
      if (titleKey !== '' && !byTitle.has(titleKey)) {
        byTitle.set(titleKey, nextIndex)
      }
      deduped.push(item)
      continue
    }

    const existing = deduped[index]!
    const winner = betterRelease(item, existing) ? item : existing
    const loser = winner === item ? existing : item
    const merged = mergeRelease(winner, loser)
    deduped[index] = merged
    byKey.set(key, index)
    byKey.set(releaseKey(merged), index)
  }
  return deduped
}

export interface MagnetRow {
  item: SearchItem
  /** Stable unique React key. */
  key: string
  /** Cleaned release group name; "" when ungrouped. */
  fansub: string
  /** Display title without a redundant leading group bracket. */
  title: string
  facts: ReleaseFacts
  /** Formatted size such as "6.6 GB", or "". */
  size: string
  /** Formatted date "YYYY-MM-DD", or "". */
  date: string
  /** Normalized source id with any `plugin:` prefix stripped. */
  sourceId: string
  /** Whether this release represents a multi-episode batch or Blu-ray box. */
  isBatch: boolean
}

function seederRank(seeders: number | null | undefined): number {
  return typeof seeders === 'number' && Number.isFinite(seeders) ? seeders : -1
}

/**
 * Deduplicate raw search items and map them into display rows ordered by
 * seeders desc -> date desc -> source score desc (matching animego index order).
 */
export function toMagnetRows(items: readonly SearchItem[]): MagnetRow[] {
  const valid = items.filter(
    (item) => item != null && typeof item.title === 'string' && typeof item.magnet === 'string',
  )
  const deduped = dedupeReleases(valid)
  const ranked = deduped.map((item, order) => ({
    item,
    order,
    seeders: seederRank(item.seeders),
    dateMs: parseDateMs(item.date),
    score: sourceScore(item),
  }))
  ranked.sort(
    (a, b) =>
      b.seeders - a.seeders ||
      b.dateMs - a.dateMs ||
      b.score - a.score ||
      a.order - b.order,
  )
  const seen = new Map<string, number>()
  return ranked.map(({ item }) => {
    const base = releaseKey(item)
    const n = seen.get(base) ?? 0
    seen.set(base, n + 1)
    const fansub = cleanFansub(item.group) || cleanFansub(item.fansub)
    const facts = parseReleaseFacts(item.title)
    return {
      item,
      key: n === 0 ? base : `${base}#${n}`,
      fansub,
      title: titleWithoutGroup(item.title, fansub),
      facts,
      size: formatSize(item.size),
      date: formatReleaseDate(item.date),
      sourceId: sourceIdOf(item.source),
      isBatch: item.kind === 'batch' || facts.episode?.kind === 'batch' || isBatchRelease(item),
    }
  })
}

// ── Subtitle filtering & fansub strip ──

export type SubFilter = 'all' | 'simp' | 'trad' | 'both'

export const SUB_FILTERS: readonly SubFilter[] = ['all', 'simp', 'trad', 'both']

/** 简体 includes 简繁 and 繁体 includes 简繁; 简繁 matches only releases carrying both scripts. */
export function matchesSubFilter(script: SubtitleScript | null, filter: SubFilter): boolean {
  switch (filter) {
    case 'all':
      return true
    case 'simp':
      return script === 'simp' || script === 'both'
    case 'trad':
      return script === 'trad' || script === 'both'
    case 'both':
      return script === 'both'
  }
}

export interface FansubCell {
  /** `null` is "all groups"; `""` represents ungrouped rows. */
  key: string | null
  count: number
}

/**
 * Build release-group strip cells: "all" (`null`) first, then groups sorted by
 * count desc preserving first-appearance order on ties. Keeps `selectedFansub`
 * at count 0 when filtered empty so the user sees what the list is narrowed to.
 */
export function fansubCells(
  rows: readonly MagnetRow[],
  subFilter: SubFilter,
  selectedFansub: string | null,
): FansubCell[] {
  const counts = new Map<string, number>()
  let total = 0
  for (const row of rows) {
    if (!matchesSubFilter(row.facts.script, subFilter)) continue
    total += 1
    counts.set(row.fansub, (counts.get(row.fansub) ?? 0) + 1)
  }
  const groups = [...counts.entries()]
    .map(([key, count], order) => ({ key, count, order }))
    .sort((a, b) => b.count - a.count || a.order - b.order)
    .map(({ key, count }) => ({ key, count }))
  const cells: FansubCell[] = [{ key: null, count: total }, ...groups]
  if (selectedFansub !== null && !counts.has(selectedFansub)) {
    cells.push({ key: selectedFansub, count: 0 })
  }
  return cells
}

export function visibleRows(
  rows: readonly MagnetRow[],
  subFilter: SubFilter,
  selectedFansub: string | null,
): MagnetRow[] {
  return rows.filter(
    (row) =>
      matchesSubFilter(row.facts.script, subFilter) &&
      (selectedFansub === null || row.fansub === selectedFansub),
  )
}

// ── Episode badges & subtitle tags ──

const MAX_EPISODE = 9999

export function episodeLabel(
  episode: ReleaseEpisode,
  seasonEpisodes: number | null,
  offset: number | undefined,
): ReleaseEpisode {
  if (episode === null || episode.kind === 'batch') return episode
  const { n } = episode
  const shift = offset !== undefined && offset > 0 ? offset : 0
  if (seasonEpisodes !== null && Number.isInteger(seasonEpisodes) && seasonEpisodes > 0) {
    if (n <= seasonEpisodes) return episode
    const local = n - shift
    return shift > 0 && local >= 1 && local <= seasonEpisodes ? { kind: 'single', n: local } : null
  }
  return shift > 0 && n > shift ? null : episode
}

function rowEpisode(row: MagnetRow): ReleaseEpisode {
  if (row.isBatch) return { kind: 'batch' }
  if (row.facts.episode !== null) return row.facts.episode
  const ep = row.item.episode
  const kind = row.item.kind
  const isMain = kind === undefined || kind === 'main' || kind === 'movie'
  if (isMain && typeof ep === 'number' && Number.isSafeInteger(ep) && ep > 0 && ep <= MAX_EPISODE) {
    return { kind: 'single', n: ep }
  }
  return null
}

/**
 * Compute the episode badge label for a row, translating continuous multi-season
 * numbering using `offset` when `seasonEpisodes` is known.
 */
export function episodeBadgeText(
  row: MagnetRow,
  seasonEpisodes: number | null | undefined,
  offset: number | null | undefined,
): { text: string; isWord: boolean } | null {
  const label = episodeLabel(rowEpisode(row), seasonEpisodes ?? null, offset ?? undefined)
  if (label === null) return null
  if (label.kind === 'batch') return { text: '合集', isWord: true }
  return { text: `第 ${label.n} 集`, isWord: false }
}

const SCRIPT_TAG: Record<SubtitleScript, string> = {
  simp: '简体',
  trad: '繁体',
  both: '简繁',
}

const EMBED_TAG: Record<SubtitleEmbed, string> = {
  hard: '内嵌',
  soft: '内封',
}

/** Build the Chinese subtitle badge text (e.g. `"简繁内封"`, `"简体内嵌"`, `"繁体"`), or `null`. */
export function subTagText(facts: Pick<ReleaseFacts, 'script' | 'embed'>): string | null {
  if (!facts.script) return null
  const script = SCRIPT_TAG[facts.script]
  return facts.embed ? `${script}${EMBED_TAG[facts.embed]}` : script
}

// ── Title variants & accent tone tokens ──

export type TitleVariantKind = 'chinese' | 'romaji' | 'english' | 'native'

export interface TitleVariant {
  kind: TitleVariantKind
  value: string
}

export type TitleVariantInput =
  | Pick<MediaSummary, 'title' | 'titleRomaji' | 'titleEnglish' | 'titleNative'> & {
      titleChinese?: string | null
    }
  | {
      title?: string | null
      titleChinese?: string | null
      titleRomaji?: string | null
      titleEnglish?: string | null
      titleNative?: string | null
    }

/**
 * Build deduplicated title search variants in order: `chinese / romaji / english / native`.
 * When `titleChinese` is absent and `media.title` is merely a fallback copy of another title
 * (e.g. romaji), it is not labeled as `chinese`.
 */
export function titleVariants(media: TitleVariantInput): TitleVariant[] {
  const otherKeys = new Set(
    [media.titleRomaji, media.titleEnglish, media.titleNative]
      .map((s) => s?.trim().toLowerCase() ?? '')
      .filter(Boolean),
  )
  const rawTitle = media.title?.trim() ?? ''
  const chineseCandidate =
    media.titleChinese !== undefined
      ? media.titleChinese
      : rawTitle && !otherKeys.has(rawTitle.toLowerCase())
        ? rawTitle
        : null

  const candidates: [TitleVariantKind, string | null | undefined][] = [
    ['chinese', chineseCandidate],
    ['romaji', media.titleRomaji],
    ['english', media.titleEnglish],
    ['native', media.titleNative],
  ]

  const seen = new Set<string>()
  const out: TitleVariant[] = []
  for (const [kind, raw] of candidates) {
    const value = raw?.trim() ?? ''
    const key = value.toLowerCase()
    if (!value || seen.has(key)) continue
    seen.add(key)
    out.push({ kind, value })
  }
  return out
}

function oklchCss(lightness: number, chroma: number, hue: number | null, alpha?: number): string {
  const body =
    hue === null || !Number.isFinite(hue) ? `${lightness}% 0 0` : `${lightness}% ${chroma} ${hue}`
  return alpha === undefined ? `oklch(${body})` : `oklch(${body} / ${alpha})`
}

/**
 * Accent CSS custom properties for the magnet drawer, matching animego's OKLCH ladder.
 * A `null` hue yields neutral grey at the same lightness steps.
 */
export function magnetToneVars(hue: number | null): Record<string, string> {
  return {
    '--tone': oklchCss(76, 0.085, hue),
    '--tone-dim': oklchCss(76, 0.085, hue, 0.15),
    '--tone-line': oklchCss(76, 0.085, hue, 0.35),
    '--tone-hover': oklchCss(82, 0.085, hue),
    '--on': oklchCss(18, 0.04, hue),
  }
}
