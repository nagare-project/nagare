// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { copyText } from '../../lib/clipboard'
import { addDownload, fetchSettings, fetchSources, searchMagnets, streamPluginMagnets } from '../../lib/endpoints'
import type { SearchItem, SettingsData, SourcesData } from '../../lib/endpoints'
import { fetchEpisodeOffset } from '../../lib/episodeOffset'
import { mount } from '../../test/harness'
import { accessibleName, getAllByRole, getByRole, queryByRole } from '../../test/queries'
import { installLocalStorage } from '../../test/storage'
import { MediaTorrentButton } from './MediaTorrentButton'
import { airedEpisodeCount } from './releaseEpisodes'

const shared = vi.hoisted(() => ({ play: vi.fn() }))
vi.mock('../torrent/TorrentPlayContext', () => ({
  useTorrentPlayback: () => ({
    state: { phase: 'idle' },
    status: null,
    zeroPeerSeconds: 0,
    busy: false,
    play: shared.play,
    selectFile: vi.fn(),
    retry: vi.fn(),
    cancel: vi.fn(),
  }),
}))
vi.mock('../../lib/endpoints', async (original) => ({
  ...(await original<typeof import('../../lib/endpoints')>()),
  fetchSettings: vi.fn(),
  fetchSources: vi.fn(),
  searchMagnets: vi.fn(),
  streamPluginMagnets: vi.fn(),
  addDownload: vi.fn(),
}))
vi.mock('../../lib/episodeOffset', async (original) => ({
  ...(await original<typeof import('../../lib/episodeOffset')>()),
  fetchEpisodeOffset: vi.fn(),
}))
vi.mock('../../lib/clipboard', () => ({
  copyText: vi.fn(),
}))

const media = {
  id: 7,
  title: '测试动画',
  titleNative: 'テスト',
  titleRomaji: 'Test Anime',
  titleEnglish: 'Test Animation',
  episodes: 13,
  watched: 1,
  genres: [],
  status: 'FINISHED',
  posterTones: {
    hue: 72.1,
    tone: '#cbb864',
    quiet: '#ab9c57',
    mid: '#7a6f3d',
    low: '#232011',
    onTone: '#151205',
  },
  episodeTitles: [{ episode: 2, title: '第二话的标题' }],
}

const identity = {
  anilistId: 7,
  titles: ['测试动画', 'Test Anime', 'テスト', 'Test Animation'],
}

const sources: SourcesData = {
  sources: [
    {
      id: 'local-rule',
      name: '本机规则',
      homepage: '',
      enabled: true,
      capabilities: { seeders: true, priority: 1 },
      hasSelfTest: false,
    },
  ],
  rules: { remoteUrl: '', localDir: '/tmp/rules', dir: '/tmp/rules', loaded: 1, errors: [], lastLoadedAt: 1, lastSyncAt: null },
}

const settings = {
  torrent: { enabled: true },
} as SettingsData

const magnet = 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567'
const show = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, 'showModal')
const close = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, 'close')

const release = (id: number, group: string, episode?: number, extra: Partial<SearchItem> = {}): SearchItem => ({
  title: `[${group}] 测试动画 - ${episode !== undefined ? String(episode).padStart(2, '0') : '合集'} [1080p][简繁内封]`,
  magnet: `magnet:?xt=urn:btih:${String(id).padStart(40, '0')}`,
  size: '1 GB',
  fansub: null,
  date: '2026-10-10T12:00:00Z',
  source: 'local-rule',
  group,
  episode,
  kind: 'main',
  resolution: '1080p',
  ...extra,
})

const batch = (id: number, group: string, low: number, high: number, extra: Partial<SearchItem> = {}): SearchItem =>
  release(id, group, undefined, {
    title: `[${group}] 测试动画 [${String(low).padStart(2, '0')}-${String(high).padStart(2, '0')}] [1080p][简繁内封]`,
    kind: 'batch',
    episodeRange: { low, high },
    ...extra,
  })

beforeEach(() => {
  shared.play.mockReset()
  installLocalStorage()
  vi.mocked(fetchSources).mockReset().mockResolvedValue(sources)
  vi.mocked(fetchSettings).mockReset().mockResolvedValue(settings)
  vi.mocked(fetchEpisodeOffset).mockReset().mockResolvedValue({ known: true, offset: 0 })
  vi.mocked(copyText).mockReset().mockResolvedValue(true)
  vi.mocked(streamPluginMagnets).mockReset().mockImplementation(async (_q, _c, onEvent) => {
    onEvent({ event: 'done' })
  })
  vi.mocked(addDownload).mockReset().mockImplementation(async (_locator, title) => ({
    id: 'abc',
    title,
    root: '/dl',
    state: 'metadata',
    addedAt: 1,
    bytesDone: 0,
    peers: 0,
    seeders: 0,
    downRate: 0,
  }))
  vi.mocked(searchMagnets).mockReset().mockResolvedValue({
    query: media.title,
    items: [
      {
        title: '[Group] 测试动画 02 [1080p][简体]',
        magnet,
        size: '1 GB',
        fansub: '字幕组',
        date: '2026-10-11T12:00:00Z',
        source: 'local-rule',
        seeders: 8,
        episode: 2,
        kind: 'main',
      },
    ],
    sources: [{ source: 'local-rule', state: 'ok', count: 1, rawCount: 1, dropped: 0, latencyMs: 10 }],
  })
  Object.defineProperty(HTMLDialogElement.prototype, 'showModal', {
    configurable: true,
    value() {
      this.open = true
      this.setAttribute('open', '')
    },
  })
  Object.defineProperty(HTMLDialogElement.prototype, 'close', {
    configurable: true,
    value() {
      if (!this.open) return
      this.open = false
      this.removeAttribute('open')
      this.dispatchEvent(new Event('close'))
    },
  })
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
  if (show) Object.defineProperty(HTMLDialogElement.prototype, 'showModal', show)
  else Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal')
  if (close) Object.defineProperty(HTMLDialogElement.prototype, 'close', close)
  else Reflect.deleteProperty(HTMLDialogElement.prototype, 'close')
})

const ALL = { hidden: true } as const
const searchInput = (container: HTMLElement) =>
  getByRole(container, 'textbox', { name: '搜索磁力', ...ALL }) as HTMLInputElement
const submitSearch = async (container: HTMLElement) =>
  act(async () => {
    searchInput(container).form!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
  })
const setSearchText = async (container: HTMLElement, value: string) =>
  act(async () => {
    const input = searchInput(container)
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
const rows = (container: HTMLElement) => {
  const list = queryByRole(container, 'list', { name: '磁力资源列表', ...ALL })
  return list === null ? [] : getAllByRole(list, 'listitem', ALL)
}
const rowTitles = (container: HTMLElement) =>
  rows(container).map((row) => row.querySelector('p')?.textContent ?? '')
const fansubGroup = (container: HTMLElement) => getByRole(container, 'group', { name: '字幕组', ...ALL })
const fansubButtons = (container: HTMLElement) =>
  getAllByRole(fansubGroup(container), 'button', ALL) as HTMLButtonElement[]
const fansubBtn = (container: HTMLElement, label: string) =>
  fansubButtons(container).find((btn) => btn.querySelector('b')?.textContent === label) ?? null
const subFilterGroup = (container: HTMLElement) => getByRole(container, 'group', { name: '字幕语言', ...ALL })
const subFilterBtn = (container: HTMLElement, label: string) =>
  getByRole(subFilterGroup(container), 'button', { name: label, ...ALL }) as HTMLButtonElement
const variantGroup = (container: HTMLElement) =>
  queryByRole(container, 'group', { name: '按标题语言搜索', ...ALL })
const variantBtn = (container: HTMLElement, label: string) =>
  getByRole(variantGroup(container)!, 'button', { name: label, ...ALL }) as HTMLButtonElement
const playIn = (row: HTMLElement) =>
  getByRole(row, 'button', { name: /^(播放|选择文件)$/, ...ALL }) as HTMLButtonElement
const copyIn = (row: HTMLElement) =>
  queryByRole(row, 'button', { name: '复制磁力', ...ALL }) as HTMLButtonElement | null
const downloadIn = (row: HTMLElement) =>
  getByRole(row, 'button', { name: /^(下载|加入中…|已加入)$/, ...ALL }) as HTMLButtonElement
const cardEntry = (container: HTMLElement) =>
  getByRole(container, 'button', { name: `按字幕组查找磁力：${media.title}` })
const dialogOf = (container: HTMLElement) => getByRole(container, 'dialog', ALL) as HTMLDialogElement
const button = (container: HTMLElement, text: string) =>
  getAllByRole(container, 'button', ALL).find((item) => item.textContent?.includes(text)) as
    | HTMLButtonElement
    | undefined

describe('磁力抽屉与列表（1:1 MagnetPanel）', () => {
  it('inline 挂载即按全标题搜索，展示头部计数与播放提示；重新渲染仅换作品时才重搜', async () => {
    const { container, rerender, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(searchMagnets).toHaveBeenCalledExactlyOnceWith(media.title, {
      altTitles: ['Test Anime', 'テスト', 'Test Animation'],
    })
    expect(vi.mocked(streamPluginMagnets).mock.calls[0]?.[1]).toEqual({
      episode: 2,
      anilistId: 7,
      altTitles: ['Test Anime', 'テスト', 'Test Animation'],
    })
    expect(container.textContent).toContain('磁力资源 1 / 1 条')
    expect(rowTitles(container)).toEqual(['[Group] 测试动画 02 [1080p][简体]'])

    await act(async () => playIn(rows(container)[0]!).click())
    expect(shared.play.mock.calls[0]?.[0]).toEqual({
      magnet,
      title: '[Group] 测试动画 02 [1080p][简体]',
      episodeHint: 2,
      ...identity,
    })

    await rerender(<MediaTorrentButton media={{ ...media, watched: 2 }} inline />)
    expect(searchMagnets).toHaveBeenCalledOnce()

    await rerender(
      <MediaTorrentButton
        media={{ id: 9, title: '另一部作品', episodes: 12, watched: 0, genres: [] }}
        inline
      />,
    )
    expect(vi.mocked(searchMagnets).mock.calls.map((call) => call[0])).toEqual([media.title, '另一部作品'])
    await unmount()
  })

  it('带 bgmId 时一并传给插件来源搜索', async () => {
    const { unmount } = await mount(<MediaTorrentButton media={{ ...media, bgmId: 665390 }} inline />)
    expect(vi.mocked(streamPluginMagnets).mock.calls[0]?.[1]).toMatchObject({
      episode: 2,
      anilistId: 7,
      bgmId: 665390,
    })
    await unmount()
  })

  it('搜索框输入关键词提交只搜该词；留空提交回到全标题搜索', async () => {
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    await setSearchText(container, '测试动画 1080p')
    await submitSearch(container)
    expect(vi.mocked(searchMagnets).mock.calls[1]).toEqual(['测试动画 1080p'])
    expect(vi.mocked(streamPluginMagnets).mock.calls[1]?.[1]).toMatchObject({ altTitles: [] })

    await setSearchText(container, '   ')
    await submitSearch(container)
    expect(vi.mocked(searchMagnets).mock.calls[2]).toEqual([
      media.title,
      { altTitles: ['Test Anime', 'テスト', 'Test Animation'] },
    ])
    await unmount()
  })

  it('标题语言切换条（中文 / Romaji / English / 日本語）：点选搜单标题，再点重置回全标题', async () => {
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(variantGroup(container)).not.toBeNull()
    const romaji = variantBtn(container, 'Romaji')
    expect(romaji.getAttribute('aria-pressed')).toBe('false')

    await act(async () => romaji.click())
    expect(romaji.getAttribute('aria-pressed')).toBe('true')
    expect(searchInput(container).value).toBe('Test Anime')
    expect(vi.mocked(searchMagnets).mock.calls[1]).toEqual(['Test Anime'])

    await act(async () => romaji.click())
    expect(romaji.getAttribute('aria-pressed')).toBe('false')
    expect(searchInput(container).value).toBe('')
    expect(vi.mocked(searchMagnets).mock.calls[2]).toEqual([
      media.title,
      { altTitles: ['Test Anime', 'テスト', 'Test Animation'] },
    ])
    await unmount()
  })

  it('字幕组横条与简繁字幕过滤联动：显示数量、保持选择、清空筛选恢复全部', async () => {
    vi.mocked(searchMagnets).mockResolvedValue({
      query: media.title,
      sources: [],
      items: [
        release(1, 'A组', 1, { seeders: 30, title: '[A组] 测试动画 - 01 [1080p][简体内封]' }),
        release(2, 'A组', 2, { seeders: 20, title: '[A组] 测试动画 - 02 [1080p][繁体内嵌]' }),
        release(3, 'B组', 3, { seeders: 15, title: '[B组] 测试动画 - 03 [1080p][简繁内封]' }),
        release(4, '', 4, { seeders: 5, title: '测试动画 - 04 [720p]', group: undefined, fansub: null }),
      ],
    })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(fansubButtons(container).map((b) => b.querySelector('b')?.textContent)).toEqual([
      '全部',
      'A组',
      'B组',
      '未署名',
    ])
    expect(fansubBtn(container, '全部')?.getAttribute('aria-pressed')).toBe('true')

    // 点选字幕组 A组
    await act(async () => fansubBtn(container, 'A组')!.click())
    expect(fansubBtn(container, 'A组')?.getAttribute('aria-pressed')).toBe('true')
    expect(rows(container)).toHaveLength(2)
    expect(rowTitles(container)).toEqual([
      '测试动画 - 01 [1080p][简体内封]',
      '测试动画 - 02 [1080p][繁体内嵌]',
    ])

    // 切到「繁体」：A组 剩 1 条，B组（简繁）仍有 1 条
    await act(async () => subFilterBtn(container, '繁体').click())
    expect(subFilterBtn(container, '繁体').getAttribute('aria-pressed')).toBe('true')
    expect(rows(container)).toHaveLength(1)
    expect(rowTitles(container)).toEqual(['测试动画 - 02 [1080p][繁体内嵌]'])
    expect(fansubBtn(container, '全部')?.querySelector('span')?.textContent).toBe('2')

    // 切到「简繁」：A组 在该过滤下为 0 条，但横条保留 A组 并显示「清空筛选」
    await act(async () => subFilterBtn(container, '简繁').click())
    expect(rows(container)).toHaveLength(0)
    expect(fansubBtn(container, 'A组')?.querySelector('span')?.textContent).toBe('0')
    expect(container.textContent).toContain('没有符合筛选条件的资源')
    await act(async () => button(container, '清空筛选')!.click())
    expect(rows(container)).toHaveLength(4)
    expect(fansubBtn(container, '全部')?.getAttribute('aria-pressed')).toBe('true')
    await unmount()
  })

  it('连续季集号偏移换算、合集与 fileIndex 提示、去前缀标题', async () => {
    vi.mocked(fetchEpisodeOffset).mockResolvedValue({ known: true, offset: 14 })
    vi.mocked(searchMagnets).mockResolvedValue({
      query: media.title,
      sources: [],
      items: [
        release(1, 'ANi', 23, { seeders: 90, title: '[ANi] 测试动画 - 23 [1080P][Baha][WEB-DL][CHT]' }),
        batch(2, 'LoliHouse', 1, 13, { seeders: 50, fileIndex: 3 }),
      ],
    })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    const list = rows(container)
    expect(list).toHaveLength(2)
    // 23 - 14 = 9
    expect(list[0]!.textContent).toContain('第 9 集')
    expect(list[0]!.textContent).toContain('1080P')
    expect(list[0]!.textContent).toContain('繁体')
    expect(list[0]!.textContent).toContain('WEB')
    expect(list[1]!.textContent).toContain('合集')
    expect(playIn(list[0]!).textContent).toContain('播放')
    expect(playIn(list[1]!).textContent).toContain('选择文件')

    await act(async () => playIn(list[0]!).click())
    expect(shared.play.mock.calls[0]?.[0]).toMatchObject({ episodeHint: 23 })

    await act(async () => playIn(list[1]!).click())
    expect(shared.play.mock.calls[1]?.[0].episodeHint).toBeUndefined()
    expect(shared.play.mock.calls[1]?.[0].suggestedFileIndex).toBe(3)
    await unmount()
  })

  it('超过 40 条时分批渲染，点击「显示更多」加载下一批', async () => {
    const many = Array.from({ length: 55 }, (_, i) =>
      release(i + 1, 'SubsPlease', i + 1, { seeders: 100 - i }),
    )
    vi.mocked(searchMagnets).mockResolvedValue({ query: media.title, sources: [], items: many })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(rows(container)).toHaveLength(40)
    const more = button(container, '显示更多')!
    expect(more.textContent).toContain('还有 15 条')
    await act(async () => more.click())
    expect(rows(container)).toHaveLength(55)
    expect(button(container, '显示更多')).toBeUndefined()
    await unmount()
  })

  it('本机规则与插件并行搜索，统一加载态直到两边完成再一次切入完整列表；切换作品不串台', async () => {
    let resolveLocal!: (value: Awaited<ReturnType<typeof searchMagnets>>) => void
    const localPending = new Promise<Awaited<ReturnType<typeof searchMagnets>>>((resolve) => {
      resolveLocal = resolve
    })
    const emits: Parameters<typeof streamPluginMagnets>[2][] = []
    const finishPlugin: (() => void)[] = []
    vi.mocked(searchMagnets).mockReturnValueOnce(localPending)
    vi.mocked(streamPluginMagnets).mockImplementation(async (_q, _c, onEvent) => {
      emits.push(onEvent)
      await new Promise<void>((resolve) => {
        finishPlugin.push(resolve)
      })
    })

    const { container, rerender, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    // 取消两段串行：本机规则尚未返回时，插件搜索已经并行发起
    expect(searchMagnets).toHaveBeenCalledTimes(1)
    expect(streamPluginMagnets).toHaveBeenCalledTimes(1)
    expect(fansubBtn(container, '全部')?.querySelector('span')?.textContent).toBe('–')
    expect(container.textContent).toContain('动漫花园')

    // 本机规则先回、插件仍在搜索：保持统一骨架屏，列表与字幕组横条均不提前闪出不完整结果
    await act(async () => {
      resolveLocal({ query: media.title, sources: [], items: [release(1, '本机组', 1)] })
      await localPending
    })
    expect(rows(container)).toHaveLength(0)
    expect(fansubBtn(container, '本机组')).toBeNull()
    expect(container.textContent).toContain('动漫花园')

    // 插件回完并结束：一次性切入合并后的完整列表
    await act(async () => {
      emits[0]!({ event: 'item', item: release(2, '新组', 2, { source: 'plugin:nyaa' }) })
      emits[0]!({ event: 'done' })
      finishPlugin[0]!()
    })
    expect(rows(container)).toHaveLength(2)
    expect(fansubBtn(container, '本机组')).not.toBeNull()
    expect(fansubBtn(container, '新组')).not.toBeNull()

    // 切换作品后，旧插件回调不会串入新作品
    vi.mocked(searchMagnets).mockResolvedValue({ query: '另一部', sources: [], items: [] })
    await rerender(<MediaTorrentButton media={{ id: 9, title: '另一部', episodes: 12, watched: 0, genres: [] }} inline />)
    await act(async () => {
      emits[0]!({ event: 'item', item: release(4, '过期组', 1) })
      emits[1]?.({ event: 'done' })
      finishPlugin[1]?.()
    })
    expect(fansubBtn(container, '过期组')).toBeNull()
    await unmount()
  })

  it('慢源超过 1.5s 软等待窗口时立刻展示快源结果，剩余源到达后静默合并', async () => {
    vi.useFakeTimers()
    const emits: Parameters<typeof streamPluginMagnets>[2][] = []
    const finishPlugin: (() => void)[] = []
    vi.mocked(searchMagnets).mockResolvedValue({ query: media.title, sources: [], items: [] })
    vi.mocked(streamPluginMagnets).mockImplementation(async (_q, _c, onEvent) => {
      emits.push(onEvent)
      await new Promise<void>((resolve) => {
        finishPlugin.push(resolve)
      })
    })

    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    await act(async () => {
      emits[0]!({ event: 'item', item: release(1, 'AniBT快组', 1, { source: 'plugin:anibt' }) })
    })
    // 1.5s 之前仍保持统一骨架屏
    expect(rows(container)).toHaveLength(0)

    // 到达 1.5s 软等待上限：立刻展示快源结果并提示同步更多源
    await act(async () => vi.advanceTimersByTime(1500))
    expect(rows(container)).toHaveLength(1)
    expect(container.textContent).toContain('同步更多源')

    // 慢源随后到达并结束：静默合并，清除提示
    await act(async () => {
      emits[0]!({ event: 'item', item: release(2, 'Mikan慢组', 2, { source: 'plugin:mikan' }) })
      emits[0]!({ event: 'done' })
      finishPlugin[0]!()
    })
    expect(rows(container)).toHaveLength(2)
    expect(container.textContent).not.toContain('同步更多源')
    await unmount()
  })

  it('本机规则失败但插件有结果时正常展示插件结果', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(searchMagnets).mockRejectedValueOnce(new Error('本机规则超时'))
    vi.mocked(streamPluginMagnets).mockImplementationOnce(async (_q, _c, onEvent) => {
      onEvent({ event: 'item', item: release(2, '插件组', 2, { source: 'plugin:nyaa' }) })
      onEvent({ event: 'done' })
    })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(rows(container)).toHaveLength(1)
    expect(fansubBtn(container, '插件组')).not.toBeNull()
    expect(queryByRole(container, 'alert', ALL)).toBeNull()
    await unmount()
  })

  it('本机规则先失败且插件仍在搜索时关闭抽屉，重开后恢复完整搜索', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.mocked(searchMagnets).mockRejectedValueOnce(new Error('本机规则超时'))
    let callCount = 0
    vi.mocked(streamPluginMagnets).mockImplementation(async (_q, _c, onEvent, signal) => {
      callCount += 1
      if (callCount === 1) {
        onEvent({ event: 'item', item: release(2, '半截组', 1, { source: 'plugin:nyaa' }) })
        await new Promise<void>((_resolve, reject) => {
          signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
        })
        return
      }
      onEvent({ event: 'item', item: release(3, '完整组', 2, { source: 'plugin:nyaa' }) })
      onEvent({ event: 'done' })
    })

    const { container, unmount } = await mount(<MediaTorrentButton media={media} drawer />)
    const trigger = getByRole(container, 'button', { name: '磁力：按字幕组查找这部作品的发布' })
    await act(async () => trigger.click())
    // 关闭中断中的抽屉
    await act(async () => getByRole(dialogOf(container), 'button', { name: '关闭' }).click())
    // 重开后应恢复搜索并拿到完整结果
    await act(async () => trigger.click())
    expect(callCount).toBe(2)
    expect(fansubBtn(container, '完整组')).not.toBeNull()
    await unmount()
  })

  it('单源失败（如 ACG.RIP 超时）不显示黄色警告横幅；全盘失败或 0 条流中断才展示重试', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    // 单源失败但另一源有结果 -> 静默容忍
    vi.mocked(searchMagnets).mockResolvedValueOnce({
      query: media.title,
      items: [release(1, 'A组', 1)],
      sources: [
        { source: 'acg', state: 'failed', count: 0, rawCount: 0, dropped: 0, latencyMs: 5000 },
        { source: 'nyaa', state: 'ok', count: 1, rawCount: 1, dropped: 0, latencyMs: 200 },
      ],
    })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(rows(container)).toHaveLength(1)
    expect(container.textContent).not.toContain('连接失败')
    expect(container.textContent).not.toContain('规则异常')
    await unmount()

    // 整轮搜索失败 -> alert + 重试按钮，点重试恢复
    vi.mocked(searchMagnets).mockRejectedValueOnce(new Error('暂时断线'))
    const failed = await mount(<MediaTorrentButton media={media} inline />)
    const alert = getByRole(failed.container, 'alert', ALL)
    expect(alert.textContent).toContain('暂时断线')
    await act(async () => getByRole(alert, 'button', { name: '重试', ...ALL }).click())
    expect(rows(failed.container)).toHaveLength(1)
    await failed.unmount()

    // 插件流中断且 0 条结果 -> alert + 重试按钮
    vi.mocked(streamPluginMagnets).mockClear()
    vi.mocked(searchMagnets).mockResolvedValueOnce({ query: media.title, items: [], sources: [] })
    vi.mocked(streamPluginMagnets).mockRejectedValueOnce(new Error('插件掉线'))
    const streamFail = await mount(<MediaTorrentButton media={media} inline />)
    const streamAlert = getByRole(streamFail.container, 'alert', ALL)
    expect(streamAlert.textContent).toContain('插件掉线')
    await act(async () => getByRole(streamAlert, 'button', { name: '重试', ...ALL }).click())
    expect(streamPluginMagnets).toHaveBeenCalledTimes(2)
    await streamFail.unmount()
  })

  it('未配置资源源与磁力引擎不可用时展示提示与设置入口', async () => {
    vi.mocked(fetchSources).mockResolvedValueOnce({ ...sources, sources: [] })
    vi.mocked(fetchSettings).mockResolvedValueOnce({ torrent: { enabled: false } } as SettingsData)
    vi.mocked(searchMagnets).mockResolvedValueOnce({ query: media.title, items: [], sources: [] })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    expect(container.textContent).toContain('尚未配置资源源')
    expect(getByRole(container, 'link', { name: '去设置', ...ALL }).getAttribute('href')).toBe('/settings#sources')
    expect(getByRole(container, 'link', { name: '查看设置', ...ALL }).getAttribute('href')).toBe('/settings#torrent')
    await unmount()
  })

  it('下载与「复制磁力」小图标按钮：下载优先使用 torrentUrl，复制展示 2s 绿色 Check 反馈并在无磁力时隐藏', async () => {
    vi.useFakeTimers()
    vi.mocked(searchMagnets).mockResolvedValue({
      query: media.title,
      sources: [],
      items: [
        batch(1, 'A组', 1, 12, { seeders: 20 }),
        release(2, 'A组', 1, {
          seeders: 10,
          magnet: '',
          torrentUrl: 'https://example.invalid/a.torrent',
        }),
      ],
    })
    const { container, unmount } = await mount(<MediaTorrentButton media={media} inline />)
    const list = rows(container)
    expect(copyIn(list[0]!)).not.toBeNull()
    expect(copyIn(list[1]!)).toBeNull()

    // 复制磁力
    const copyBtn = copyIn(list[0]!)!
    expect(copyBtn.getAttribute('data-state')).toBe('idle')
    await act(async () => copyBtn.click())
    expect(copyText).toHaveBeenCalledExactlyOnceWith(batch(1, 'A组', 1, 12).magnet)
    expect(copyBtn.getAttribute('data-state')).toBe('done')
    expect(copyBtn.getAttribute('title')).toBe('已复制')
    expect(copyBtn.querySelector('path')?.getAttribute('d')).toBe('M5 12.5l4.5 4.5L19 7.5')
    await act(async () => vi.advanceTimersByTime(2000))
    expect(copyBtn.getAttribute('data-state')).toBe('idle')

    // 下载
    await act(async () => downloadIn(list[0]!).click())
    expect(addDownload).toHaveBeenCalledExactlyOnceWith(
      { magnet: batch(1, 'A组', 1, 12).magnet },
      batch(1, 'A组', 1, 12).title,
    )
    expect(downloadIn(list[0]!).textContent).toContain('已加入')
    expect(downloadIn(list[0]!).getAttribute('data-state')).toBe('added')
    expect(container.textContent).toContain('已加入下载：')
    expect(getByRole(container, 'link', { name: '查看下载', ...ALL }).getAttribute('href')).toBe('/torrents')

    await act(async () => downloadIn(list[1]!).click())
    expect(vi.mocked(addDownload).mock.calls[1]?.[0]).toEqual({ torrentUrl: 'https://example.invalid/a.torrent' })
    await unmount()
  })

  it('抽屉模式：注入 posterTones 色调变量、点击触发搜索、遮罩拖选不关、Esc/关闭按钮恢复焦点', async () => {
    const { container, unmount } = await mount(<MediaTorrentButton media={media} drawer />)
    expect(queryByRole(container, 'button', { name: /^按字幕组查找磁力/, ...ALL })).toBeNull()
    const trigger = getByRole(container, 'button', { name: '磁力：按字幕组查找这部作品的发布' })
    expect(trigger.getAttribute('aria-haspopup')).toBe('dialog')
    const drawer = dialogOf(container)
    expect(drawer.style.getPropertyValue('--tone')).toContain('72.1')
    expect(accessibleName(drawer)).toBe(`磁力资源 ${media.title}`)
    expect(searchMagnets).not.toHaveBeenCalled()

    await act(async () => trigger.click())
    expect(drawer.open).toBe(true)
    expect(searchMagnets).toHaveBeenCalledOnce()
    expect(rows(container)).toHaveLength(1)

    // 面板内按下、拖到遮罩松手不关闭；在遮罩上按下并松手才关闭
    drawer.getBoundingClientRect = () => ({
      left: 600,
      right: 1000,
      top: 0,
      bottom: 800,
      width: 400,
      height: 800,
      x: 600,
      y: 0,
      toJSON: () => ({}),
    })
    const dispatchAt = (type: string, x: number, target: Element = drawer) =>
      act(async () => {
        target.dispatchEvent(new MouseEvent(type, { bubbles: true, clientX: x, clientY: 100 }))
      })
    await dispatchAt('pointerdown', 700, searchInput(container))
    await dispatchAt('click', 10)
    expect(drawer.open).toBe(true)

    await dispatchAt('pointerdown', 10)
    await dispatchAt('click', 10)
    expect(drawer.open).toBe(false)
    expect(document.activeElement).toBe(trigger)

    // 重开不重复搜索；输入法组字期间按 Escape 不关闭；普通 Escape 关闭并交还焦点
    await act(async () => trigger.click())
    expect(searchMagnets).toHaveBeenCalledOnce()
    await act(async () => {
      drawer.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true }))
    })
    expect(drawer.open).toBe(true)
    await act(async () => {
      drawer.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(drawer.open).toBe(false)
    expect(document.activeElement).toBe(trigger)

    // 关闭按钮同样关闭并还焦点
    await act(async () => trigger.click())
    await act(async () => getByRole(drawer, 'button', { name: '关闭' }).click())
    expect(drawer.open).toBe(false)
    expect(document.activeElement).toBe(trigger)
    await unmount()
  })

  it('卡片弹窗触发与播放后自动关闭', async () => {
    const { container, unmount } = await mount(<MediaTorrentButton media={media} />)
    await act(async () => cardEntry(container).click())
    expect(dialogOf(container).open).toBe(true)
    expect(rows(container)).toHaveLength(1)
    await act(async () => playIn(rows(container)[0]!).click())
    expect(dialogOf(container).open).toBe(false)
    await unmount()
  })

  it('在线选集仍只列已播出的集数', () => {
    expect(airedEpisodeCount({ ...media, episodes: null, status: 'RELEASING', nextAiring: { episode: 5, at: 1 } })).toBe(4)
    expect(airedEpisodeCount({ ...media, episodes: 12, watched: 0, status: 'NOT_YET_RELEASED' })).toBe(0)
  })
})
