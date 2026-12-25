import { streamPluginMagnets, type PluginSource, type SearchItem, type SourceCandidate } from '../../lib/endpoints'
import { releaseChineseScore } from './chineseSubtitles'
import { catalogIdentity, isBatchRelease, seasonOfTitle } from './releaseEpisodes'
import type { SourcePlaybackRequest } from './SourcePlaybackContext'

const BATCH_SEARCH_MS = 3000
const bd = /BD-?(?:Rip|Box)/i

function normalize(title: string): string {
  return title.normalize('NFKC').toLowerCase().replace(/\s+/g, ' ').trim()
}

export function catalogSeason(titles: string[]): number | undefined {
  const seasons = new Set(titles.map(seasonOfTitle).filter(n => n !== undefined))
  if (seasons.size > 1) return undefined
  const season = [...seasons][0] ?? 1
  return season > 0 && season <= 99 ? season : undefined
}

export function finishedSeries(media: SourcePlaybackRequest['media']): boolean {
  return media.status === 'FINISHED' && (!media.format || media.format === 'TV' || media.format === 'ONA')
}

function matchesSeason(title: string, season: number, fallback?: number): boolean {
  const markers = title.normalize('NFKC').match(/\bS\d{1,2}(?=E\d|\b)|Season\s*\d{1,2}|第\s*[一二三四五六七八九十\d]+\s*[季期部]/gi) ?? []
  if (markers.some(marker => seasonOfTitle(marker) !== season)) return false
  if (/(?:\bS|Season\s*)\d{1,2}\s*[-~+&]\s*S?\d{1,2}\b(?!\s*[-~]\s*\d)/i.test(title)) return false
  return (seasonOfTitle(title) ?? (markers.length ? season : fallback)) === season
}

export function matchesResolvedEpisode(candidate: SourceCandidate, request: SourcePlaybackRequest): boolean {
  if (!finishedSeries(request.media)) return true
  const season = catalogSeason(catalogIdentity(request.media).titles ?? [])
  if (!season) return false
  const { metadata, match } = candidate
  if (metadata.episode && metadata.episode !== request.episode) return false
  if (match.episodeNumber && match.episodeNumber !== request.episode) return false
  const title = metadata.title ?? ''
  const episode = /\bS\d{1,2}E(\d{1,4})\b/i.exec(title)
  return (!episode || Number(episode[1]) === request.episode) && matchesSeason(title, season, season)
}

// 全作品搜索也会返回续作和特典，只接受独立的目录标题和同季正片。
export function matchesBatch(item: SearchItem, titles: string[], episode: number): boolean {
  if (!isBatchRelease(item) || (item.kind && !['batch', 'main'].includes(item.kind))) return false
  if (/剧场版|劇場版|外传|外傳|\b(?:OVA|OAD|Movie|Special|NCOP|NCED)\b/i.test(item.title)) return false
  const season = catalogSeason(titles)
  if (!season || (item.season !== undefined && item.season !== season)) return false
  if (!matchesSeason(item.title, season, item.season ?? 1)) return false
  const range = item.episodeRange
  if (range && (episode < range.low || episode > range.high)) return false
  const title = normalize(item.title)
  return titles.some(alias => {
    const name = normalize(alias)
    const i = title.indexOf(name)
    if (i < 0 || name.length < 2) return false
    const before = title.slice(0, i)
    const after = title.slice(i + name.length)
    if (before.trim() && !/[\]】[【/|]\s*$/u.test(before)) return false
    return /^(?:$|\s*[\[\]【】(/|]|\s+(?:s\d{1,2}\b|season\s*\d|第|bd|batch|合集|全\d|\d+\s*[-~]))/u.test(after)
  })
}

export async function findFinishedBatch(request: SourcePlaybackRequest, sources: PluginSource[], signal: AbortSignal): Promise<SourceCandidate | undefined> {
  const { media, episode } = request
  const titles = catalogIdentity(media).titles ?? []
  const enabled = new Map(sources.filter(s => s.enabled && s.kind === 'bt').map(s => ['plugin:' + s.id, s]))
  if (!enabled.size || !titles.length) return
  const controller = new AbortController()
  const abort = () => controller.abort()
  signal.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(abort, BATCH_SEARCH_MS)
  const matches: { item: SearchItem; source: PluginSource }[] = []
  let all = false
  try {
    await streamPluginMagnets(media.title, {
      episode, anilistId: media.id, altTitles: titles.slice(1),
      ...(media.bgmId === undefined ? {} : { bgmId: media.bgmId }),
      ...(media.year === undefined ? {} : { year: media.year }),
    }, event => {
      if (event.event === 'scope') all = event.scope === 'all'
      if (!all || event.event !== 'item') return
      const item = event.item
      const source = enabled.get(item.source)
      if (!source || !(item.magnet || item.torrentUrl) || (item.seeders ?? 0) <= 0) return
      if (matchesBatch(item, titles, episode)) matches.push({ item, source })
    }, controller.signal)
  } catch (error) {
    if (!controller.signal.aborted) throw error
  } finally {
    clearTimeout(timer)
    signal.removeEventListener('abort', abort)
  }
  const best = matches.sort(({ item: a }, { item: b }) =>
    releaseChineseScore(b) - releaseChineseScore(a) ||
    (b.seeders ?? 0) - (a.seeders ?? 0) ||
    Number(bd.test(b.title)) - Number(bd.test(a.title)),
  )[0]
  if (!best || signal.aborted) return
  const { item, source } = best
  return {
    schema: 'nagare-candidate/v1', id: 'finished-batch', sourceId: source.id, tier: source.tier,
    match: { basis: ['title', 'batch'], subjectTitle: media.title }, matchConfidence: 1,
    transport: {
      type: 'torrent', magnet: item.magnet, ...(item.torrentUrl ? { torrentUrl: item.torrentUrl } : {}),
      ...(item.infohash ? { infoHash: item.infohash } : {}),
    },
    metadata: { title: item.title, ...(item.seeders === undefined ? {} : { seeders: item.seeders }),
      ...(item.resolution ? { resolution: item.resolution } : {}) },
  }
}
