import { describe, expect, it } from 'vitest'
import type { SearchItem } from '../../lib/endpoints'
import {
  cleanFansub,
  dedupeReleases,
  episodeBadgeText,
  episodeLabel,
  fansubCells,
  formatReleaseDate,
  formatSize,
  magnetToneVars,
  matchesSubFilter,
  parseReleaseFacts,
  releaseKey,
  SOURCE_LABELS,
  SUB_FILTERS,
  subTagText,
  titleVariants,
  titleWithoutGroup,
  toMagnetRows,
  visibleRows,
} from './magnetModel'
import type { MediaSummary } from './types'

function item(title: string, extra: Partial<SearchItem> = {}): SearchItem {
  const idx = (title.length * 7 + (extra.source?.length ?? 0)) % 100
  return {
    title,
    magnet: `magnet:?xt=urn:btih:${'0'.repeat(38)}${String(idx).padStart(2, '0')}&dn=${encodeURIComponent(title)}`,
    size: '1.2 GB',
    fansub: null,
    date: '2026-08-22T13:17:35Z',
    source: 'dmhy',
    ...extra,
  }
}

function localDay(iso: string): string {
  const d = new Date(iso)
  return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
}

describe('cleanFansub & titleWithoutGroup', () => {
  it('strips zero-width marks and whitespace from fansub names', () => {
    expect(cleanFansub('7³ACG\u200b')).toBe('7³ACG')
    expect(cleanFansub('  NC-Raws\ufeff ')).toBe('NC-Raws')
    expect(cleanFansub(null)).toBe('')
    expect(cleanFansub(undefined)).toBe('')
  })

  it('strips matching CJK or scene leading group brackets', () => {
    expect(titleWithoutGroup('[NC-Raws] 文豪野犬 - 41 (CR 1920x1080)', 'NC-Raws')).toBe(
      '文豪野犬 - 41 (CR 1920x1080)',
    )
    expect(
      titleWithoutGroup('【TSDM字幕组】[Re:从零开始的异世界生活 第4季][16]', 'TSDM字幕组'),
    ).toBe('[Re:从零开始的异世界生活 第4季][16]')
    expect(titleWithoutGroup('[7³ACG\u200b] Sousou no Frieren', '7³ACG')).toBe('Sousou no Frieren')
    expect(titleWithoutGroup('[SubsPlease] Show - 05 [1080p]', 'SubsPlease')).toBe('Show - 05 [1080p]')
  })

  it('keeps leading brackets that do not match the fansub exactly', () => {
    expect(titleWithoutGroup('[黒ネズミたち] 葬送的芙莉蓮 第二季 - 05', 'Kirara Fantasia')).toBe(
      '[黒ネズミたち] 葬送的芙莉蓮 第二季 - 05',
    )
    expect(titleWithoutGroup('[爱恋&漫猫字幕社][1月新番][葬送的芙莉莲]', '爱恋字幕社')).toBe(
      '[爱恋&漫猫字幕社][1月新番][葬送的芙莉莲]',
    )
    expect(titleWithoutGroup('[NC-Raws] Show', '')).toBe('[NC-Raws] Show')
    expect(titleWithoutGroup('[NC-Raws]', 'NC-Raws')).toBe('[NC-Raws]')
  })
})

describe('parseReleaseFacts', () => {
  it.each<[string, ReturnType<typeof parseReleaseFacts>['episode']]>([
    ['[Nix-Raws] Re：从零开始的异世界生活 第四季 / Re Zero S04E19 [CR WEB-DL 1080p AVC AAC][简繁内封]', { kind: 'single', n: 19 }],
    ['[jibaketa合成] 葬送的芙莉蓮 第二季 - 10 END [粵日雙語+內封繁體中文字幕]', { kind: 'single', n: 10 }],
    ['[Group] Show - 05v2 [1080p]', { kind: 'single', n: 5 }],
    ['[Group] Show 第05话 [1080p]', { kind: 'single', n: 5 }],
    ['【TSDM字幕组】[Re:从零开始的异世界生活 第4季][16][HEVC-10bit 1080p AAC]', { kind: 'single', n: 16 }],
    ['[晚街与灯][Re:Zero 4th Season][19 - 总第85][WebRip][1080P_AVC_AAC][简日双语内嵌]', { kind: 'single', n: 19 }],
    ['[Group] Show EP07 [1080p]', { kind: 'single', n: 7 }],
    ['[Group] Show 08 [1080p]', { kind: 'single', n: 8 }],
    ['[豌豆字幕组&LoliHouse] 史莱姆 第四季 - 24(96) [WebRip 1080p HEVC-10bit][简繁外挂字幕][END]', { kind: 'single', n: 24 }],
    ['[SubsPlease] Spy x Family S2 - 05 (1080p) [ABCD1234].mkv', { kind: 'single', n: 5 }],
    ['[Group] Kaiju No. 8 - 10 [1080p]', { kind: 'single', n: 10 }],
    ['[Group] Show - 03 [1080p x265-10bit]', { kind: 'single', n: 3 }],
    ['[Erai-raws] Sousou no Frieren 2nd Season [1080p CR WEBRip HEVC AAC][MultiSub] (unofficial batch)', { kind: 'batch' }],
    ['[云光字幕组]葬送的芙莉莲 第二季 [合集][简体双语][1080p]', { kind: 'batch' }],
    ['[晚街与灯][Re:Zero 4th 合集 全][总第67~85][WebRip]', { kind: 'batch' }],
    ['[Group] Show [01-12 Fin][WebRip 1080p]', { kind: 'batch' }],
    ['[Group] Show [1 - 12][1080p]', { kind: 'batch' }],
    ['[7³ACG] Sousou no Frieren 2nd Season [BDRip 1080p x265 OPUS]', { kind: 'batch' }],
    ['[Group] Show [2026][1080P]', null],
    ['[JMAX] [2026.10.04] EDテーマ [FLAC]', null],
    ['[Group] Show - 12.5 [1080p]', null],
  ])('parses episode for %s', (title, expected) => {
    expect(parseReleaseFacts(title).episode).toEqual(expected)
  })

  it('parses subtitle script and embed mode accurately', () => {
    expect(parseReleaseFacts('[Group] Show - 01 [简繁内封]')).toMatchObject({ script: 'both', embed: 'soft' })
    expect(parseReleaseFacts('[Group] Show - 01 [簡繁內封]')).toMatchObject({ script: 'both', embed: 'soft' })
    expect(parseReleaseFacts('[Group] Show - 01 [CHS&CHT]')).toMatchObject({ script: 'both', embed: null })
    expect(parseReleaseFacts('[Group] Show - 01 [GB&BIG5]')).toMatchObject({ script: 'both', embed: null })
    expect(parseReleaseFacts('[Group] Show - 01 [简日双语内嵌]')).toMatchObject({ script: 'simp', embed: 'hard' })
    expect(parseReleaseFacts('[桜都字幕组][Show][08][GB][1080P]')).toMatchObject({ script: 'simp', embed: null })
    expect(parseReleaseFacts('[Group] Show - 01 [CHS]')).toMatchObject({ script: 'simp', embed: null })
    expect(parseReleaseFacts('[Group] Show - 01 [繁日雙語內嵌]')).toMatchObject({ script: 'trad', embed: 'hard' })
    expect(parseReleaseFacts('[Group] Show - 19 [ViuTV][WEB-DL][CHT][1080p]')).toMatchObject({ script: 'trad', embed: null, source: 'WEB', resolution: '1080P' })
    expect(parseReleaseFacts('[Group] Show - 01 [BIG5][简繁外挂字幕]')).toMatchObject({ script: 'both', embed: null })
    // "GB" after a number is file size, not Simplified Chinese
    expect(parseReleaseFacts('[Group] Show - 01 [1080p] 1.2 GB').script).toBeNull()
    expect(parseReleaseFacts('[Group] Show - 01 [1080p][700GB]').script).toBeNull()
  })

  it('parses resolution, codec, and source', () => {
    expect(parseReleaseFacts('[Group] Show S2 4k 2160p x265 [BDRip]')).toMatchObject({
      resolution: '2160P',
      codec: 'HEVC',
      source: 'BDRip',
    })
    expect(parseReleaseFacts('[Group] Show [1080p AV1][Baha]')).toMatchObject({
      resolution: '1080P',
      codec: 'AV1',
      source: 'WEB',
    })
    expect(parseReleaseFacts('[Group] Show (720p x264 CR WEB-DL)')).toMatchObject({
      resolution: '720P',
      codec: 'AVC',
      source: 'WEB',
    })
  })
})

describe('formatReleaseDate & formatSize', () => {
  it('formats RFC 3339, RFC 1123, date-only, and Mikan zoneless timestamps', () => {
    expect(formatReleaseDate('2026-08-11T22:07:00Z')).toBe(localDay('2026-08-11T22:07:00Z'))
    expect(formatReleaseDate('Sat, 22 Aug 2026 21:17:35 +0800')).toBe(localDay('2026-08-22T13:17:35Z'))
    expect(formatReleaseDate('2026-05-11T17:35:00')).toBe(localDay('2026-05-11T09:35:00Z'))
    expect(formatReleaseDate('2026-08-30')).toBe('2026-08-30')
    expect(formatReleaseDate(null)).toBe('')
    expect(formatReleaseDate('')).toBe('')
    expect(formatReleaseDate('not a date')).toBe('')
  })

  it('normalizes binary units and suppresses unusable sizes', () => {
    expect(formatSize('6.6 GiB')).toBe('6.6 GB')
    expect(formatSize('352 MiB')).toBe('352 MB')
    expect(formatSize('4.5 GB')).toBe('4.5 GB')
    expect(formatSize('0 KB')).toBe('')
    expect(formatSize('12 B')).toBe('')
    expect(formatSize('')).toBe('')
    expect(formatSize(null)).toBe('')
    expect(formatSize('unknown')).toBe('')
  })
})

describe('dedupeReleases & toMagnetRows', () => {
  const hash = 'abcdef0123456789abcdef0123456789abcdef01'
  const magnet = `magnet:?xt=urn:btih:${hash}`

  it('folds duplicates by seeders desc -> has seeders -> SOURCE_SCORE and preserves metadata', () => {
    // 1. Seeders wins over higher source score
    const lowSeedTosho = item('[Group] Show - 01', {
      magnet,
      infohash: hash.toUpperCase(),
      source: 'tosho',
      seeders: 2,
      fansub: null,
    })
    const highSeedDmhy = item('[Group] Show - 01', {
      magnet,
      source: 'dmhy',
      seeders: 15,
      fansub: 'LoliHouse',
      group: 'LoliHouse',
      fileIndex: 3,
      torrentUrl: 'https://example.com/1.torrent',
    })
    expect(dedupeReleases([lowSeedTosho, highSeedDmhy])).toEqual([
      expect.objectContaining({
        source: 'dmhy',
        seeders: 15,
        fansub: 'LoliHouse',
        group: 'LoliHouse',
        fileIndex: 3,
        torrentUrl: 'https://example.com/1.torrent',
      }),
    ])

    // 2. Having seeders (even 0) beats missing seeders; preserves metadata from loser
    const noSeedGarden = item('[Group] Show - 01', {
      magnet,
      source: 'garden',
      group: '桜都字幕组',
      fansub: '桜都字幕组',
      torrentUrl: 'https://garden.example/t.torrent',
    })
    const zeroSeedMikan = item('[Group] Show - 01', {
      magnet,
      source: 'plugin:mikan',
      seeders: 0,
      fileIndex: 1,
    })
    expect(dedupeReleases([noSeedGarden, zeroSeedMikan])).toEqual([
      expect.objectContaining({
        source: 'plugin:mikan',
        seeders: 0,
        group: '桜都字幕组',
        fansub: '桜都字幕组',
        fileIndex: 1,
        torrentUrl: 'https://garden.example/t.torrent',
      }),
    ])

    // 3. Equal seeders tie-breaks by SOURCE_SCORE (tosho:6 > garden:5 > acg:4 > nyaa:3 > dmhy:2 > mikan:1)
    const fromMikan = item('[Group] Show - 01', {
      magnet,
      source: 'mikan',
      seeders: 10,
      fansub: 'A组',
      torrentUrl: 'https://mikan.example/a.torrent',
    })
    const fromTosho = item('[Group] Show - 01', {
      magnet,
      source: 'plugin:tosho',
      seeders: 10,
    })
    const fromGarden = item('[Group] Show - 01', {
      magnet,
      source: 'garden',
      seeders: 10,
      fileIndex: 4,
    })
    expect(dedupeReleases([fromMikan, fromTosho, fromGarden])).toEqual([
      expect.objectContaining({
        source: 'plugin:tosho',
        seeders: 10,
        fansub: 'A组',
        torrentUrl: 'https://mikan.example/a.torrent',
        fileIndex: 4,
      }),
    ])
  })

  it('maps and sorts rows by seeders desc -> date desc -> source score desc', () => {
    const rows = toMagnetRows([
      item('[A组] Ep 01 [1080p][简体]', {
        infohash: 'aaaa'.repeat(10),
        source: 'mikan',
        seeders: 5,
        date: '2026-08-20T10:00:00Z',
        fansub: 'A组\u200b',
      }),
      item('[B组] Ep 02 [1080p][繁體]', {
        infohash: 'bbbb'.repeat(10),
        source: 'garden',
        seeders: 5,
        date: '2026-08-22T10:00:00Z',
        group: 'B组',
      }),
      item('[C组] Ep 03 [1080p][简繁内封]', {
        infohash: 'cccc'.repeat(10),
        source: 'plugin:tosho',
        seeders: 5,
        date: '2026-08-22T10:00:00Z',
        fansub: 'C组',
      }),
      item('[D组] Ep 04 [BDRip]', {
        infohash: 'dddd'.repeat(10),
        source: 'dmhy',
        seeders: 20,
        date: '2026-08-01T10:00:00Z',
        fansub: 'D组',
      }),
      item('Ep 05 [1080p]', {
        infohash: 'eeee'.repeat(10),
        source: 'nyaa',
        seeders: undefined,
        date: '2026-08-25T10:00:00Z',
      }),
    ])

    expect(rows.map((r) => r.fansub)).toEqual(['D组', 'C组', 'B组', 'A组', ''])
    expect(rows[0]!.isBatch).toBe(true)
    expect(rows[1]!.sourceId).toBe('tosho')
    expect(rows[1]!.title).toBe('Ep 03 [1080p][简繁内封]')
    expect(rows[3]!.fansub).toBe('A组')
    expect(rows[3]!.title).toBe('Ep 01 [1080p][简体]')
    expect(releaseKey(rows[0]!.item)).toBe('dddd'.repeat(10))
  })

  it('deduplicates hashless releases (e.g. ACG.RIP) against same-title releases without merging distinct infohashes', () => {
    const title = '[ToonsHub] 冰之城墙 第二季 / The Ramparts of Ice Season 2 - 11 [DSNP][1080P]'
    const hashA = '23ced33852b2e381991748e4ca97d9fe96356f3c'
    const hashB = 'f46e3a20f470ad13c2bc32f95c6010fea338b687'

    // acg (no hash) arrives BEFORE anibt (has hash): folds into one and keeps hashed anibt
    const acgFirst = dedupeReleases([
      item(title, {
        magnet: '',
        infohash: undefined,
        torrentUrl: 'https://acg.rip/t/370272.torrent',
        source: 'plugin:acg',
        fansub: 'ToonsHub',
      }),
      item(title, {
        magnet: `magnet:?xt=urn:btih:${hashA}`,
        infohash: hashA,
        torrentUrl: 'https://anibt.net/api/torrent/rel_1.torrent',
        source: 'plugin:anibt',
        fansub: 'ToonsHub',
      }),
    ])
    expect(acgFirst).toHaveLength(1)
    expect(acgFirst[0]!.source).toBe('plugin:anibt')
    expect(acgFirst[0]!.infohash).toBe(hashA)

    // anibt arrives BEFORE two duplicate hashless acg entries: all fold into one
    const anibtFirst = dedupeReleases([
      item(title, {
        magnet: `magnet:?xt=urn:btih:${hashA}`,
        infohash: hashA,
        source: 'plugin:anibt',
        fansub: 'ToonsHub',
      }),
      item(`  ${title}  `, {
        magnet: '',
        infohash: undefined,
        torrentUrl: 'https://acg.rip/t/368060.torrent',
        source: 'plugin:acg',
      }),
      item(title, {
        magnet: '',
        infohash: undefined,
        torrentUrl: 'https://acg.rip/t/367548.torrent',
        source: 'plugin:acg',
      }),
    ])
    expect(anibtFirst).toHaveLength(1)
    expect(anibtFirst[0]!.infohash).toBe(hashA)
    expect(anibtFirst[0]!.torrentUrl).toBe('https://acg.rip/t/368060.torrent')

    // Two releases with DISTINCT infohashes and identical title must NOT be merged
    const distinctHashes = dedupeReleases([
      item(title, { magnet: `magnet:?xt=urn:btih:${hashA}`, infohash: hashA, source: 'plugin:anibt' }),
      item(title, { magnet: `magnet:?xt=urn:btih:${hashB}`, infohash: hashB, source: 'plugin:nyaa' }),
    ])
    expect(distinctHashes).toHaveLength(2)
  })
})

describe('SUB_FILTERS, matchesSubFilter, fansubCells, visibleRows', () => {
  it('supports all four subtitle filters', () => {
    expect(SUB_FILTERS).toEqual(['all', 'simp', 'trad', 'both'])
    expect(matchesSubFilter('both', 'simp')).toBe(true)
    expect(matchesSubFilter('both', 'trad')).toBe(true)
    expect(matchesSubFilter('simp', 'both')).toBe(false)
    expect(matchesSubFilter('trad', 'simp')).toBe(false)
    expect(matchesSubFilter(null, 'simp')).toBe(false)
    expect(matchesSubFilter(null, 'all')).toBe(true)
  })

  it('orders fansubCells by count desc preserving appearance order and keeps empty selected group', () => {
    const rows = toMagnetRows([
      item('[A组] Show - 01 [简繁内封]', { infohash: '1'.repeat(40), fansub: 'A组', seeders: 10 }),
      item('[B组] Show - 01 [简体]', { infohash: '2'.repeat(40), fansub: 'B组', seeders: 9 }),
      item('[A组] Show - 02 [简繁内封]', { infohash: '3'.repeat(40), fansub: 'A组', seeders: 8 }),
      item('[C组] Show - 01 [繁體]', { infohash: '4'.repeat(40), fansub: 'C组', seeders: 7 }),
      item('[B组] Show - 02 [简体]', { infohash: '5'.repeat(40), fansub: 'B组', seeders: 6 }),
      item('Show - 03 [CHT]', { infohash: '6'.repeat(40), fansub: null, seeders: 5 }),
      item('[A组] Show - 03 [简繁内封]', { infohash: '7'.repeat(40), fansub: 'A组', seeders: 4 }),
    ])

    expect(fansubCells(rows, 'all', null)).toEqual([
      { key: null, count: 7 },
      { key: 'A组', count: 3 },
      { key: 'B组', count: 2 },
      { key: 'C组', count: 1 },
      { key: '', count: 1 },
    ])

    expect(fansubCells(rows, 'trad', 'B组')).toEqual([
      { key: null, count: 5 },
      { key: 'A组', count: 3 },
      { key: 'C组', count: 1 },
      { key: '', count: 1 },
      { key: 'B组', count: 0 },
    ])

    expect(visibleRows(rows, 'simp', 'A组').map((r) => r.title)).toEqual([
      'Show - 01 [简繁内封]',
      'Show - 02 [简繁内封]',
      'Show - 03 [简繁内封]',
    ])
    expect(visibleRows(rows, 'all', '').map((r) => r.title)).toEqual(['Show - 03 [CHT]'])
    expect(visibleRows(rows, 'both', 'B组')).toEqual([])
  })
})

describe('episodeBadgeText & episodeLabel', () => {
  it('translates continuous episode numbering via offset', () => {
    const [ep23] = toMagnetRows([item('[A组] Show - 23 [1080p]')])
    expect(episodeBadgeText(ep23!, 12, 14)).toEqual({ text: '第 9 集', isWord: false })

    const [ep38] = toMagnetRows([item('[綠茶字幕組] 葬送的芙莉蓮 S2 [38][1080p]')])
    expect(episodeBadgeText(ep38!, 10, 28)).toEqual({ text: '第 10 集', isWord: false })
    expect(episodeBadgeText(ep38!, 10, undefined)).toBeNull()
    expect(episodeBadgeText(ep38!, 10, 0)).toBeNull()
  })

  it('handles batches, inside-season episodes, unknown season length, and SP exclusion', () => {
    const [batchRow] = toMagnetRows([item('[A组] Show [01-12][1080p]')])
    expect(episodeBadgeText(batchRow!, 12, 14)).toEqual({ text: '合集', isWord: true })

    const [ep7] = toMagnetRows([item('[A组] Show - 07 [1080p]')])
    expect(episodeBadgeText(ep7!, 10, 28)).toEqual({ text: '第 7 集', isWord: false })

    const [ep85] = toMagnetRows([item('[A组] Show - 85 [1080p]')])
    expect(episodeBadgeText(ep85!, null, 66)).toBeNull()

    const [spRow] = toMagnetRows([item('[A组] Show SP01 [1080p]', { kind: 'sp', episode: 1 })])
    expect(episodeBadgeText(spRow!, 12, 0)).toBeNull()

    expect(episodeLabel({ kind: 'single', n: 13 }, null, 11)).toBeNull()
  })
})

describe('titleVariants', () => {
  it('returns deduplicated variants in chinese / romaji / english / native order', () => {
    const media: MediaSummary = {
      id: 182255,
      title: '葬送的芙莉莲 第二季',
      titleRomaji: 'Sousou no Frieren 2nd Season',
      titleEnglish: "Frieren: Beyond Journey's End Season 2",
      titleNative: '葬送のフリーレン 第2期',
      episodes: 10,
      watched: 0,
      genres: [],
    }
    expect(titleVariants(media)).toEqual([
      { kind: 'chinese', value: '葬送的芙莉莲 第二季' },
      { kind: 'romaji', value: 'Sousou no Frieren 2nd Season' },
      { kind: 'english', value: "Frieren: Beyond Journey's End Season 2" },
      { kind: 'native', value: '葬送のフリーレン 第2期' },
    ])
  })

  it('deduplicates case-insensitively and avoids tagging fallback romaji title as chinese', () => {
    const noChinese: MediaSummary = {
      id: 1,
      title: 'Bocchi the Rock!',
      titleRomaji: 'Bocchi the Rock!',
      titleEnglish: 'BOCCHI THE ROCK!',
      titleNative: '  ',
      episodes: 12,
      watched: 0,
      genres: [],
    }
    expect(titleVariants(noChinese)).toEqual([{ kind: 'romaji', value: 'Bocchi the Rock!' }])

    expect(
      titleVariants({
        titleChinese: null,
        titleRomaji: 'Kore Kaite Shine',
        titleEnglish: 'Draw This, Then Die!',
        titleNative: 'これ描いて死ね',
      }),
    ).toEqual([
      { kind: 'romaji', value: 'Kore Kaite Shine' },
      { kind: 'english', value: 'Draw This, Then Die!' },
      { kind: 'native', value: 'これ描いて死ね' },
    ])
  })
})

describe('magnetToneVars, SOURCE_LABELS, subTagText', () => {
  it('generates oklch tokens for a hue and neutral grey for null', () => {
    expect(magnetToneVars(225.4)).toEqual({
      '--tone': 'oklch(76% 0.085 225.4)',
      '--tone-dim': 'oklch(76% 0.085 225.4 / 0.15)',
      '--tone-line': 'oklch(76% 0.085 225.4 / 0.35)',
      '--tone-hover': 'oklch(82% 0.085 225.4)',
      '--on': 'oklch(18% 0.04 225.4)',
    })
    expect(magnetToneVars(null)).toEqual({
      '--tone': 'oklch(76% 0 0)',
      '--tone-dim': 'oklch(76% 0 0 / 0.15)',
      '--tone-line': 'oklch(76% 0 0 / 0.35)',
      '--tone-hover': 'oklch(82% 0 0)',
      '--on': 'oklch(18% 0 0)',
    })
  })

  it('provides SOURCE_LABELS and subTagText', () => {
    expect(SOURCE_LABELS).toEqual({
      dmhy: '动漫花园',
      garden: 'Anime Garden',
      anibt: 'AniBT',
      nyaa: 'Nyaa',
      mikan: '蜜柑',
      acg: 'ACG.RIP',
      tosho: 'AnimeTosho',
    })
    expect(subTagText({ script: 'both', embed: 'soft' })).toBe('简繁内封')
    expect(subTagText({ script: 'simp', embed: 'hard' })).toBe('简体内嵌')
    expect(subTagText({ script: 'trad', embed: null })).toBe('繁体')
    expect(subTagText({ script: null, embed: 'soft' })).toBeNull()
  })
})
