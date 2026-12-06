import { describe, expect, it } from 'vitest'
import { toSiteNumbers } from './episodeOffset'

const entries = (m: Map<number, number>) => [...m.entries()].sort((a, b) => a[0] - b[0])

describe('toSiteNumbers', () => {
  it('优先使用匹配的 anime-relations 规则偏移', () => {
    const part2 = Array.from({ length: 13 }, (_, i) => 13 + i)
    expect(entries(toSiteNumbers(part2, 13, { known: true, offset: 60, ruleOffsets: [12] })))
      .toEqual(part2.map(n => [n, n - 12]))

    // 第一条规则套不上时跳到下一条
    expect(entries(toSiteNumbers(part2, 13, { known: false, offset: 0, ruleOffsets: [24, 12] })))
      .toEqual(part2.map(n => [n, n - 12]))
  })

  it('规则偏移需要越界证据：全部落在 1..total 内时不平移', () => {
    expect(entries(toSiteNumbers([13], 13, { known: false, offset: 0, ruleOffsets: [12] }))).toEqual([[13, 13]])
    expect(entries(toSiteNumbers([1, 2, 3], 13, { known: false, offset: 0, ruleOffsets: [12] }))).toEqual([[1, 1], [2, 2], [3, 3]])
  })

  it('规则偏移套不上时回退到前作累计偏移', () => {
    const nums = Array.from({ length: 13 }, (_, i) => 61 + i)
    expect(entries(toSiteNumbers(nums, 13, { known: true, offset: 60, ruleOffsets: [12] })))
      .toEqual(nums.map(n => [n, n - 60]))
    expect(entries(toSiteNumbers([38], 10, { known: true, offset: 28 }))).toEqual([[38, 10]])
  })

  it('支持负规则偏移（如第 0 集顺延到第 1 集）', () => {
    expect(entries(toSiteNumbers([0, 1, 2], 3, { known: false, offset: 0, ruleOffsets: [-1] })))
      .toEqual([[0, 1], [1, 2], [2, 3]])
  })

  it('冰之城墙 第二季：连续编号 16..22 整组平移，且支持与 S02E01 混排', () => {
    const off = { known: true, offset: 14, ruleOffsets: [14] }
    expect(entries(toSiteNumbers([16, 17, 18, 19, 20, 21, 22], 13, off)))
      .toEqual([[16, 2], [17, 3], [18, 4], [19, 5], [20, 6], [21, 7], [22, 8]])

    // 同一分组里混有分季编号 1 和续编 16..18：1 保持不动，超出总集数的 16..18 平移到 2..4
    expect(entries(toSiteNumbers([1, 16, 17, 18], 13, off)))
      .toEqual([[1, 1], [16, 2], [17, 3], [18, 4]])

    // 两季全混在同一分组里（1..14 + 16..22）：目标集号已被占用，不强行平移
    const bothSeasons = [...Array.from({ length: 14 }, (_, i) => i + 1), 16, 17, 18]
    expect(entries(toSiteNumbers(bothSeasons, 13, off)))
      .toEqual(bothSeasons.map(n => [n, n]))
  })

  it('总集数未知时：仅在已知偏移且全部集号大于偏移时整组平移', () => {
    expect(entries(toSiteNumbers([16, 17, 18], null, { known: true, offset: 14, ruleOffsets: [14] })))
      .toEqual([[16, 2], [17, 3], [18, 4]])
    expect(entries(toSiteNumbers([1, 16, 17], undefined, { known: true, offset: 14 })))
      .toEqual([[1, 1], [16, 16], [17, 17]])
    expect(entries(toSiteNumbers([16, 17], undefined, { known: false, offset: 0, ruleOffsets: [14] })))
      .toEqual([[16, 16], [17, 17]])
  })

  it('未知偏移或空偏移保持原集号不变', () => {
    expect(entries(toSiteNumbers([16, 17], 13, null))).toEqual([[16, 16], [17, 17]])
    expect(entries(toSiteNumbers([16, 17], 13, { known: false, offset: 0 }))).toEqual([[16, 16], [17, 17]])
    expect(entries(toSiteNumbers([1, 2], 13, { known: true, offset: 0 }))).toEqual([[1, 1], [2, 2]])
  })
})
