import { apiFetch, ApiError } from './api'

/**
 * 一部作品之前（沿前作关系）一共有多少集 TV 正片。字幕组常常跨季连续编号：
 * 前作 12 集时，第二季第 3 集在发布标题里叫 15。
 *
 * known 为 false 表示 animego 算不出来 —— 与「前面没有作品」（known=true、offset=0）是两回事，
 * 绝不能当 0 用：拿没人确认过的起点去换算集号，正是这个接口要防的错。
 */
export interface EpisodeOffset {
  known: boolean
  offset: number
  ruleOffsets?: number[]
}

function cleanRuleOffsets(value: unknown): number[] | undefined {
  if (!Array.isArray(value)) return undefined
  const out: number[] = []
  for (const v of value) {
    if (typeof v === 'number' && Number.isSafeInteger(v) && v !== 0 && !out.includes(v)) out.push(v)
  }
  return out.length > 0 ? out : undefined
}

/** GET /api/anime/{id}/episode-offset（公开元数据，只读 animego 的元数据线） */
export async function fetchEpisodeOffset(anilistId: number, signal?: AbortSignal): Promise<EpisodeOffset> {
  const data = await apiFetch<unknown>(`/api/anime/${anilistId}/episode-offset`, signal === undefined ? undefined : { signal })
  if (typeof data !== 'object' || data === null || typeof (data as { known?: unknown }).known !== 'boolean') {
    throw new ApiError('集号偏移的响应格式无效', 200)
  }
  const { known, offset, ruleOffsets } = data as { known: boolean; offset?: unknown; ruleOffsets?: unknown }
  const rules = cleanRuleOffsets(ruleOffsets)
  const base: EpisodeOffset = !known || typeof offset !== 'number' || !Number.isSafeInteger(offset) || offset < 0
    ? { known: false, offset: 0 }
    : { known: true, offset }
  return rules === undefined ? base : { ...base, ruleOffsets: rules }
}

/** 偏移能不能拿来换算：已知且确有前作（offset 为 0 时两种编号本来就一样） */
export function usableOffset(offset: EpisodeOffset | null | undefined): number | undefined {
  return offset?.known === true && offset.offset > 0 ? offset.offset : undefined
}

function ruleShiftApplies(numbers: readonly number[], total: number, shift: number): boolean {
  if (shift === 0 || numbers.length === 0) return false
  let anyOutside = false
  for (const n of numbers) {
    if (n < 1 || n > total) anyOutside = true
    const site = n - shift
    if (site < 1 || site > total) return false
  }
  return anyOutside
}

function offsetApplies(numbers: readonly number[], total: number, offset: number): boolean {
  if (offset <= 0 || numbers.length === 0) return false
  return numbers.every(n => {
    const site = n - offset
    return site >= 1 && site <= total
  })
}

/**
 * 把本地文件里的集号换算成作品集号（对齐 animego 的 episodeOffset.ts 与后端 player/episodes.go）：
 *  1. 已知总集数时：先试 anime-relations 的 ruleOffsets（要求至少有一集越出 1..total 且整组平移后落入 1..total）；
 *     再试前作累计 offset（整组平移后落入 1..total）；
 *     仍套不上时处理混排场景（同一组里既有分季编号也有续编）：只把超出 total 且平移后落入 1..total 且不与已有集号冲突的集号平移。
 *  2. 总集数未知时：仅在 offset 已知且整组集号都严格大于 offset 时整组平移（与 player.placeWithoutTotal 一致）。
 */
export function toSiteNumbers(
  numbers: readonly number[],
  total: number | null | undefined,
  episodeOffset: EpisodeOffset | null | undefined,
): Map<number, number> {
  const distinct = [...new Set(numbers.filter(n => Number.isSafeInteger(n) && n >= 0))]
  const out = new Map(distinct.map(n => [n, n] as const))
  if (distinct.length === 0 || episodeOffset == null) return out

  const offset = usableOffset(episodeOffset)
  const rules = episodeOffset.ruleOffsets ?? []

  if (typeof total !== 'number' || !Number.isSafeInteger(total) || total <= 0) {
    if (offset !== undefined && Math.min(...distinct) > offset) {
      for (const n of distinct) out.set(n, n - offset)
    }
    return out
  }

  for (const shift of rules) {
    if (!ruleShiftApplies(distinct, total, shift)) continue
    for (const n of distinct) out.set(n, n - shift)
    return out
  }

  if (offset !== undefined && offsetApplies(distinct, total, offset)) {
    for (const n of distinct) out.set(n, n - offset)
    return out
  }

  const mixedShifts = [...rules.filter(s => s > 0), ...(offset !== undefined && !rules.includes(offset) ? [offset] : [])]
  if (mixedShifts.length === 0) return out

  const held = new Set(distinct)
  for (const shift of mixedShifts) {
    let moved = false
    const next = new Map(out)
    for (const n of distinct) {
      const site = n - shift
      if (n > total && site >= 1 && site <= total && !held.has(site)) {
        next.set(n, site)
        moved = true
      }
    }
    if (moved) return next
  }
  return out
}
