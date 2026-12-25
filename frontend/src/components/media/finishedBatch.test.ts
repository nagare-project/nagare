import { describe, expect, it } from 'vitest'
import { matchesBatch } from './finishedBatch'

describe('完结番合集按季、集筛选', () => {
  const base = { kind: 'batch', source: 'plugin:bt', size: '', fansub: null, date: null, magnet: '' }
  it.each([
    ['[组] 星海 第二季 [01-12] BDRip', true],
    ['[组] Star Sea S02 [01-12]', true],
    ['Star Sea S02 - 01-12', true],
    ['Star Sea [S01E01-S01E12]', false],
    ['[组] Star Sea S01 [01-12]', false],
    ['[组] Star Sea S01-S02 [01-24]', false],
    ['[组] Star Sea S02-S03 [01-24]', false],
    ['[组] Star Sea [01-12]', false],
    ['[组] Star Sea Adventure S02 [01-12]', false],
    ['[组] Star Sea S02 OVA', false],
  ] as const)('%s', (title, expected) => {
    expect(matchesBatch({ ...base, title, episodeRange: { low: 1, high: 12 } }, ['星海 第二季', 'Star Sea'], 2)).toBe(expected)
  })

  it('拒绝范围之外的集号和冲突季号', () => {
    expect(matchesBatch({ ...base, title: '星海 [S02E01-S02E12]' }, ['星海'], 2)).toBe(false)
    const batch = { ...base, title: '星海 S02 [13-24]', episodeRange: { low: 13, high: 24 } }
    expect(matchesBatch(batch, ['星海 S02'], 2)).toBe(false)
    expect(matchesBatch({ ...batch, season: 1 }, ['星海'], 14)).toBe(false)
  })
})
