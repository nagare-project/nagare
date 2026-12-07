// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '../../test/harness'
import { accessibleName, getAllByRole, getByRole, getByText, queryByRole, queryByText } from '../../test/queries'
import { ApiError } from '../../lib/api'
import { fetchLibrary, playFile, stopPlayer } from '../../lib/endpoints'
import type { LibraryCluster, LibraryData, PlayData } from '../../lib/endpoints'
import { fetchEpisodeOffset } from '../../lib/episodeOffset'
import { setAssociation } from '../../lib/associations'
import { MediaPlayButton, nextLibraryEpisode } from './MediaPlayButton'

vi.mock('../../lib/endpoints', () => ({ fetchLibrary: vi.fn(), playFile: vi.fn(), stopPlayer: vi.fn() }))
vi.mock('../../lib/episodeOffset', async (original) => ({
  ...(await original<typeof import('../../lib/episodeOffset')>()),
  fetchEpisodeOffset: vi.fn(),
}))
vi.mock('../../lib/associations', async (original) => ({
  ...(await original<typeof import('../../lib/associations')>()),
  setAssociation: vi.fn(),
}))
const media = { id: 900, title: '演示标题', episodes: 12, watched: 8, genres: [] }
const cluster: LibraryCluster = {
  clusterKey: 'real-cluster', title: '本地文件夹名称', season: 1, episodeCount: 3, confidence: 1,
  groups: [{ groupKey: 'main', label: '正片', sortMode: 'episode', items: [
    { fileId: 'opening', fileName: 'NCOP.mkv', episode: null, kind: 'ncop', resolution: null, sizeBytes: 100, progress: null },
    { fileId: 'ep3', fileName: '第三集.mkv', episode: 3, kind: 'main', resolution: '1080p', sizeBytes: 100, progress: null },
    { fileId: 'ep2', fileName: '第二集.mkv', episode: 2, kind: 'main', resolution: '1080p', sizeBytes: 100, progress: { positionSec: 120, durationSec: 1000, completed: false } },
    { fileId: 'ep1', fileName: '第一集.mkv', episode: 1, kind: 'main', resolution: '1080p', sizeBytes: 100, progress: { positionSec: 1000, durationSec: 1000, completed: true } },
  ] }],
}
const data: LibraryData = { clusters: [cluster], folders: [], scannedAt: null, continueWatching: [] }
const associated: LibraryCluster = { ...cluster, association: { mode: 'manual', anilistId: 900, title: '目录里的作品名', setAt: 1 } }
const withClusters = (...clusters: LibraryCluster[]): LibraryData => ({ ...data, clusters })
const legacy = 'nagare:media-library:900'

const started: PlayData = { title: '本地作品', danmaku: { state: 'none' } }
const click = async (element: HTMLElement) => act(async () => element.click())
/**
 * 作品页集数列表里能播的行：名字就是可见文字，以「播放第 NN 集：」或「播放 文件名：」（附加内容）开头。
 * 附加内容收在默认折叠的一节里，照样数进来；同一集的其他版本另算（见 versionGroups）。
 */
const rowButtons = (container: HTMLElement) => getAllByRole(container, 'button', { name: /^播放(?!.*其他版本).*：/, hidden: true }) as HTMLButtonElement[]
const episodeRows = (container: HTMLElement) => rowButtons(container).filter(b => /^播放第 \d+ 集：/.test(accessibleName(b)))
const buttonNamed = (container: HTMLElement, prefix: string) => getAllByRole(container, 'button', { hidden: true }).find(b => b.textContent?.startsWith(prefix)) as HTMLButtonElement | undefined
const press = async (container: HTMLElement, prefix: string) => act(async () => buttonNamed(container, prefix)!.click())
const headings = (container: HTMLElement) => getAllByRole(container, 'heading').map(h => h.textContent)
/** 同一集的其他版本：每集一组，组名「第 NN 集的其他版本」 */
const versionGroups = (container: HTMLElement) => getAllByRole(container, 'group', { name: /的其他版本$/ })
/** 卡片上的入口按钮（弹窗外面那一个）：名字「播放 作品名」/「继续观看 作品名」 */
const entry = (container: HTMLElement) => getAllByRole(container, 'button', { name: /^(播放|继续观看) / }).find(b => b.closest('dialog') === null)!
/** 选本地作品的列表 */
const choiceList = (container: HTMLElement) => queryByRole(container, 'list', { name: '媒体库里的本地作品' })
const choices = (container: HTMLElement) => { const list = choiceList(container); return list === null ? [] : getAllByRole(list, 'listitem') }
const choiceButtons = (container: HTMLElement) => { const list = choiceList(container); return list === null ? [] : getAllByRole(list, 'button') }
/** 选好作品之后的主按钮：「继续观看 第 02 集」/「播放 第 01 集」 */
const primaryPlay = (container: HTMLElement) => getByRole(container, 'button', { name: /^(继续观看|播放) 第 \d+ 集$/ })
const closeDialog = (container: HTMLElement) => getByRole(container, 'button', { name: '关闭播放选集' })
const showAll = (container: HTMLElement) => getByRole(container, 'button', { name: '显示全部' })
const show = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, 'showModal')
const close = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, 'close')

beforeEach(() => {
  vi.mocked(fetchLibrary).mockReset().mockResolvedValue(data)
  vi.mocked(fetchEpisodeOffset).mockReset().mockResolvedValue({ known: false, offset: 0 })
  vi.mocked(playFile).mockReset().mockResolvedValue(started)
  vi.mocked(stopPlayer).mockReset().mockResolvedValue(undefined)
  vi.mocked(setAssociation).mockReset().mockResolvedValue({ mode: 'manual', anilistId: 900, setAt: 2 })
  const storage = new Map<string, string>()
  vi.stubGlobal('localStorage', {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
  })
  Object.defineProperty(HTMLDialogElement.prototype, 'showModal', { configurable: true, value: function () { this.setAttribute('open', '') } })
  Object.defineProperty(HTMLDialogElement.prototype, 'close', { configurable: true, value: function () {
    if (!this.open) return
    this.removeAttribute('open'); this.dispatchEvent(new Event('close'))
  } })
})
afterEach(() => {
  vi.unstubAllGlobals()
  if (show) Object.defineProperty(HTMLDialogElement.prototype, 'showModal', show)
  else Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal')
  if (close) Object.defineProperty(HTMLDialogElement.prototype, 'close', close)
  else Reflect.deleteProperty(HTMLDialogElement.prototype, 'close')
})

describe('Discover 播放入口', () => {
  it('认定过的本地作品：详情页直接显示真实剧集与媒体库链接，但必须点击才播放', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated))
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    expect(fetchLibrary).toHaveBeenCalledOnce()
    // 内嵌时没有弹窗（只有集数列表里「本集资料」那一个）
    expect(getAllByRole(container, 'dialog', { hidden: true }).filter(d => accessibleName(d) !== '本集资料')).toHaveLength(0)
    // 三集正片一行一集，片头收在附加内容里
    expect(episodeRows(container)).toHaveLength(3)
    expect(rowButtons(container)).toHaveLength(4)
    expect(buttonNamed(container, '继续观看 第 02 集')).toBeDefined()
    expect(headings(container)).toContain('目录里的作品名')
    expect(getByRole(container, 'link', { name: '在媒体库中打开' }).getAttribute('href')).toBe('/anime/real-cluster')
    expect(playFile).not.toHaveBeenCalled()
    await press(container, '继续观看 第 02 集')
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    expect(setAssociation).not.toHaveBeenCalled()
    await unmount()
  })

  it('以前只记在浏览器里的选择：打开时同步到后端并删掉旧记录', async () => {
    localStorage.setItem(legacy, cluster.clusterKey)
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    expect(setAssociation).toHaveBeenCalledExactlyOnceWith('real-cluster', { mode: 'manual', anilistId: 900 }, { signal: expect.any(AbortSignal) })
    expect(localStorage.getItem(legacy)).toBeNull()
    expect(rowButtons(container)).toHaveLength(4)
    await press(container, '继续观看 第 02 集')
    expect(setAssociation).toHaveBeenCalledOnce()
    await unmount()
  })

  it('旧记录同步失败：照旧可以播，说一声，旧记录留着下次再试', async () => {
    localStorage.setItem(legacy, cluster.clusterKey)
    vi.mocked(setAssociation).mockRejectedValueOnce(new Error('作品目录暂不可用'))
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    expect(container.textContent).toContain('以前在这个浏览器里选的本地作品还没能同步到媒体库（作品目录暂不可用）')
    expect(localStorage.getItem(legacy)).toBe('real-cluster')
    expect(rowButtons(container)).toHaveLength(4)
    await unmount()
  })

  it('那个分组在后端已经有了别的决定：旧记录作废，不再采用', async () => {
    localStorage.setItem(legacy, cluster.clusterKey)
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters({ ...cluster, association: { mode: 'manual', anilistId: 1, title: '别的作品', setAt: 1 } }))
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: cluster.title }} inline />)
    expect(localStorage.getItem(legacy)).toBeNull()
    expect(setAssociation).not.toHaveBeenCalled()
    expect(rowButtons(container)).toHaveLength(0)
    // 列表里能看到它对应了谁，但不能在这里改，要去它的作品页
    const [taken] = choices(container)
    expect(taken?.textContent).toContain('已对应「别的作品」')
    expect(getByRole(taken!, 'link', { name: '去「别的作品」的作品页更改对应作品' }).getAttribute('href')).toBe('/anime/real-cluster')
    expect(choiceButtons(container)).toHaveLength(0)
    await unmount()
  })

  it('详情页未关联作品时由用户挑，不按名称自动关联；挑了只是看，点播放才认定', async () => {
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: cluster.title }} inline />)
    expect(choiceButtons(container).length).toBeGreaterThan(0)
    expect(rowButtons(container)).toHaveLength(0)
    // 本地还没有这部作品的文件：说清楚怎么才能播
    expect(container.textContent).toContain('把这部番的文件放进媒体库就能播')
    await click(choiceButtons(container)[0]!)
    expect(rowButtons(container)).toHaveLength(4)
    expect(setAssociation).not.toHaveBeenCalled()
    expect(playFile).not.toHaveBeenCalled()
    await unmount()
  })

  it('媒体库里有作品、只是还没关联这一部：剧集资料照常列出，不说「库里没有」，并说明关联之后才看得到入库情况', async () => {
    const catalog = { ...media, status: 'FINISHED', episodeTitles: [{ episode: 1, title: '第一话', airDate: '2020-01-01' }] }
    const { container, unmount } = await mount(<MediaPlayButton media={catalog} inline />)
    const section = getByRole(container, 'region', { name: '剧集资料' })
    expect(section.textContent).toContain('第一话')
    expect(section.textContent).toContain('选择并关联本地作品后，可查看剧集的入库情况')
    expect(section.textContent).not.toContain('库里没有')
    await unmount()

    // 媒体库里一部作品都没有：那就是真的「库里没有」
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters())
    const empty = await mount(<MediaPlayButton media={catalog} inline />)
    expect(getByRole(empty.container, 'region', { name: '剧集资料' }).textContent).toContain('库里没有')
    expect(empty.container.textContent).toContain('把这部番的文件放进媒体库就能播')
    await empty.unmount()
  })

  it('首次由用户选作品和真实文件：点播放时先认定，认定落地之后才播放', async () => {
    let saved!: () => void
    vi.mocked(setAssociation).mockReturnValueOnce(new Promise(done => { saved = () => done({ mode: 'manual', anilistId: 900, setAt: 2 }) }))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    expect(fetchLibrary).not.toHaveBeenCalled()
    expect(entry(container).textContent).toBe('播放')
    await click(entry(container))
    expect(container.textContent).toContain('没有找到同名')
    expect(playFile).not.toHaveBeenCalled()
    await click(showAll(container))
    await click(choiceButtons(container)[0]!)
    await click(primaryPlay(container))
    expect(setAssociation).toHaveBeenCalledExactlyOnceWith('real-cluster', { mode: 'manual', anilistId: 900 }, { signal: expect.any(AbortSignal) })
    expect(playFile).not.toHaveBeenCalled()
    await act(async () => saved())
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    expect(localStorage.getItem(legacy)).toBeNull()
    expect(container.textContent).toContain('已交给 mpv 播放')
    await unmount()
  })

  it('认定失败不挡播放：照常播，并说明这一集会按文件名自动匹配', async () => {
    vi.mocked(setAssociation).mockRejectedValueOnce(new Error('作品目录暂不可用'))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    await click(showAll(container))
    await click(choiceButtons(container)[0]!)
    await click(primaryPlay(container))
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    expect(container.textContent).toContain('已交给 mpv 播放')
    expect(container.textContent).toContain('没能记住这部作品对应的本地文件夹（作品目录暂不可用）。这一集仍按文件名自动匹配')
    expect(stopPlayer).not.toHaveBeenCalled()
    await unmount()
  })

  it('因为这个分组正在播放而被拒（409）：先停掉当前播放再认定一次，然后播放', async () => {
    vi.mocked(setAssociation).mockRejectedValueOnce(new ApiError('正在播放这部作品，停止播放后再改', 409))
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: cluster.title }} inline />)
    await click(choiceButtons(container)[0]!)
    await press(container, '播放第 02 集')
    expect(stopPlayer).toHaveBeenCalledOnce()
    expect(setAssociation).toHaveBeenCalledTimes(2)
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    expect(container.textContent).not.toContain('没能记住')
    await unmount()
  })

  it('认定还没回来就关掉了弹窗：不再启动播放', async () => {
    let saved!: () => void
    vi.mocked(setAssociation).mockReturnValueOnce(new Promise(done => { saved = () => done({ mode: 'manual', anilistId: 900, setAt: 2 }) }))
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: cluster.title }} onOpenChange={() => {}} />)
    await click(entry(container))
    await click(choiceButtons(container)[0]!)
    await click(primaryPlay(container))
    await click(closeDialog(container))
    await act(async () => saved())
    expect(playFile).not.toHaveBeenCalled()
    await unmount()
  })

  it('旧记录同步失败又要自动播放：不再等第二轮认定，直接播', async () => {
    localStorage.setItem(legacy, cluster.clusterKey)
    vi.mocked(setAssociation).mockRejectedValue(new Error('作品目录暂不可用'))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    expect(setAssociation).toHaveBeenCalledOnce()
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    await unmount()
  })

  it('认定成功、播放失败：只报播放的错，不再说「没能记住」', async () => {
    vi.mocked(playFile).mockRejectedValueOnce(new Error('未找到 mpv'))
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: cluster.title }} inline />)
    await click(choiceButtons(container)[0]!)
    await press(container, '播放第 02 集')
    expect(getByRole(container, 'alert').textContent).toBe('未找到 mpv')
    expect(container.textContent).not.toContain('没能记住')
    await unmount()
  })

  it('没认过的本地作品在列表里说出自动匹配到了谁；认定的作品名也能搜到', async () => {
    const s2: LibraryCluster = { ...cluster, clusterKey: 's2', title: 'Frieren', matched: { anilistId: 7, title: '第二季' } }
    const mine: LibraryCluster = { ...cluster, clusterKey: 'mine', title: 'Frieren', association: { mode: 'manual', anilistId: 900, title: '芙莉莲', setAt: 1 } }
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(s2, mine, { ...mine, clusterKey: 'mine2' }))
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: 'Frieren' }} inline />)
    // 认定过的两个版本先被合并选中；「更换作品」回到列表
    await act(async () => getByRole(container, 'button', { name: '更换作品' }).click())
    const rows = choiceButtons(container).map(el => el.textContent)
    expect(rows.find(text => text?.includes('自动匹配到「第二季」'))).toBeTruthy()
    const search = getByRole(container, 'textbox', { name: '查找本地作品' }) as HTMLInputElement
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(search, '芙莉莲')
      search.dispatchEvent(new Event('input', { bubbles: true }))
    })
    expect(choiceButtons(container)).toHaveLength(2)
    await unmount()
  })

  it('认定过时读取最新库进度直接续播，不使用榜单的第 8 集', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    expect(entry(container).textContent).toBe('继续观看')
    await unmount()
  })

  it('自动匹配到的本地作品只代选，不自动播放（用户没确认过）', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters({ ...cluster, matched: { anilistId: 900, title: '目录里的作品名' } }))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    expect(playFile).not.toHaveBeenCalled()
    expect(getByText(container, /^自动认出的本地作品/)).toBeDefined()
    await click(primaryPlay(container))
    expect(setAssociation).toHaveBeenCalledExactlyOnceWith('real-cluster', { mode: 'manual', anilistId: 900 }, { signal: expect.any(AbortSignal) })
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    await unmount()
  })

  /** 另一个字幕组的同一批集：文件不同、集号相同 */
  const otherVersion = (base: LibraryCluster, key: string, title: string): LibraryCluster => ({
    ...base, clusterKey: key, title,
    groups: base.groups.map(g => ({ ...g, items: g.items.map(item => ({ ...item, fileId: `${item.fileId}-${key}`, fileName: `[${title}] ${item.fileName}`, group: title, progress: null })) })),
  })

  it('同一部作品有几个本地版本：合并成一张剧集表，同一集的其他版本列在那一集下面', async () => {
    const other = otherVersion(associated, 'bd-cluster', 'BD')
    const unrelated: LibraryCluster = { ...cluster, clusterKey: 'unrelated', title: '无关的番' }
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(unrelated, associated, other))
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    expect(choiceList(container)).toBeNull()
    expect(getByText(container, /^本地有 2 个版本/)).toBeDefined()
    // 每个集号一行（不是两行），另一个版本挂在那一行下面；进度在哪个版本上就以哪个为主
    expect(episodeRows(container)).toHaveLength(3)
    expect(versionGroups(container)).toHaveLength(3)
    expect(buttonNamed(container, '继续观看 第 02 集')).toBeDefined()
    const alt = buttonNamed(container, '播放第 03 集的其他版本：')!
    await act(async () => alt.click())
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep3-bd-cluster')
    expect(setAssociation).not.toHaveBeenCalled()
    await unmount()
  })

  it('认定过的版本旁边多了一个自动认出的版本：下一集在认定过的版本里，一键续播照常', async () => {
    const auto = { ...otherVersion(cluster, 'auto-cluster', 'ANi'), matched: { anilistId: 900, title: '目录里的作品名' } }
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated, auto))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    expect(setAssociation).not.toHaveBeenCalled()
    await unmount()
  })

  it('弹窗里的剧集列表也列出同一集的其他版本', async () => {
    const auto = { ...otherVersion(cluster, 'auto-cluster', 'ANi'), matched: { anilistId: 900, title: '目录里的作品名' } }
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters({ ...cluster, matched: { anilistId: 900 } }, auto))
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    const rows = getAllByRole(getByRole(container, 'dialog', { name: media.title }), 'button', { name: /^播放/ }).map(b => b.textContent ?? '')
    expect(rows.some(text => text.includes('其他版本（ANi · 1080p）'))).toBe(true)
    await unmount()
  })

  it('用户自己从列表里挑的分组不说成「自动认出」', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(cluster))
    // 列表默认按作品名筛选：作品名与文件夹名一致，才列得出来
    const { container, unmount } = await mount(<MediaPlayButton media={{ ...media, title: '本地文件夹名称' }} inline />)
    await click(choiceButtons(container)[0]!)
    expect(getByRole(container, 'button', { name: '更换作品' })).toBeDefined()
    expect(queryByText(container, /^自动认出的本地作品/)).toBeNull()
    await unmount()
  })

  it('合并显示时播放自动认出的那个版本：认定的是那一集所在的分组', async () => {
    const auto = { ...otherVersion(cluster, 'auto-cluster', 'ANi'), matched: { anilistId: 900, title: '目录里的作品名' } }
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated, auto))
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    expect(getByText(container, /^自动认出的本地作品/)).toBeDefined()
    const alt = buttonNamed(container, '播放第 03 集的其他版本：')!
    await act(async () => alt.click())
    expect(setAssociation).toHaveBeenCalledExactlyOnceWith('auto-cluster', { mode: 'manual', anilistId: 900 }, { signal: expect.any(AbortSignal) })
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep3-auto-cluster')
    await unmount()
  })

  it('原来的库文件已移除时要求重选，不尝试播放失效文件', async () => {
    localStorage.setItem(legacy, 'removed-cluster')
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={() => {}} />)
    await click(entry(container))
    expect(container.textContent).toContain('已不在媒体库')
    expect(playFile).not.toHaveBeenCalled()
    expect(choiceButtons(container).length).toBeGreaterThan(0)
    await unmount()
  })

  it('读取期间关闭弹窗不会在稍后自动开始播放', async () => {
    let resolve!: (data: LibraryData) => void
    vi.mocked(fetchLibrary).mockReturnValueOnce(new Promise(done => { resolve = done }))
    const changed = vi.fn()
    const { container, unmount } = await mount(<MediaPlayButton media={media} onOpenChange={changed} />)
    await click(entry(container))
    await click(closeDialog(container))
    await act(async () => resolve(withClusters(associated)))
    expect(playFile).not.toHaveBeenCalled()
    expect(changed).toHaveBeenLastCalledWith(false)
    expect(document.activeElement).toBe(entry(container))
    await unmount()
  })

  it('播放请求在途阻止连点，失败显示错误并允许重试', async () => {
    let reject!: (error: Error) => void
    vi.mocked(playFile).mockReturnValueOnce(new Promise((_, fail) => { reject = fail }))
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated))
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    await act(async () => {
      const button = primaryPlay(container)
      button.click(); button.click()
    })
    expect(playFile).toHaveBeenCalledTimes(1)
    await act(async () => reject(new Error('未找到 mpv')))
    expect(getByRole(container, 'alert').textContent).toBe('未找到 mpv')
    await click(primaryPlay(container))
    expect(playFile).toHaveBeenCalledTimes(2)
    expect(container.textContent).toContain('已交给 mpv 播放')
    await unmount()
  })

  it('作品页 hero 接管主按钮：报出「继续看第 2 集」，点它播这一集；内嵌的播放按钮不再画', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated))
    const reported = vi.fn()
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline onPrimaryChange={reported} />)
    const primary = reported.mock.lastCall?.[0]
    expect(primary).toMatchObject({ label: '继续看第 2 集', busy: false })
    expect(buttonNamed(container, '继续观看 第 02 集')).toBeUndefined()
    await act(async () => primary.play())
    expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
    await unmount()
    // 卸载时撤掉 hero 上的按钮
    expect(reported).toHaveBeenLastCalledWith(null)
  })

  it('作品页上本地没有可播的集时，hero 不出主按钮', async () => {
    const reported = vi.fn()
    const { unmount } = await mount(<MediaPlayButton media={media} inline onPrimaryChange={reported} />)
    expect(reported).toHaveBeenLastCalledWith(null)
    await unmount()
  })

  it('内嵌工具栏展示已看/入库统计并支持列表与网格视图切换，切换不触发播放', async () => {
    const other = otherVersion(associated, 'bd-cluster', 'BD')
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(associated, other))
    const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
    expect(container.querySelector('.episode-toolbar-pill')?.textContent).toContain('2 个版本')
    expect(container.querySelector('.episode-toolbar-stat')?.textContent).toBe('已看 1 · 已入库 3 / 12')
    const listBtn = getByRole(container, 'button', { name: '列表视图' })
    const gridBtn = getByRole(container, 'button', { name: '网格视图' })
    expect(listBtn.getAttribute('aria-pressed')).toBe('true')
    expect(gridBtn.getAttribute('aria-pressed')).toBe('false')
    expect(container.querySelector('.ep-grid--list')).not.toBeNull()

    await click(gridBtn)
    expect(listBtn.getAttribute('aria-pressed')).toBe('false')
    expect(gridBtn.getAttribute('aria-pressed')).toBe('true')
    expect(container.querySelector('.ep-grid--list')).toBeNull()

    await click(listBtn)
    expect(listBtn.getAttribute('aria-pressed')).toBe('true')
    expect(container.querySelector('.ep-grid--list')).not.toBeNull()
    expect(playFile).not.toHaveBeenCalled()
    await unmount()
  })

  it('跨季连续编号与分季编号混排时，按集号偏移映射到作品集号并匹配逐集标题', async () => {
    const s2Media = {
      id: 213805,
      title: '冰之城墙 第二季',
      episodes: 13,
      watched: 1,
      genres: [],
      episodeTitles: [
        { episode: 1, title: '曇雨天', airDate: '2026-10-01' },
        { episode: 2, title: '走走停停', airDate: '2026-10-08' },
        { episode: 3, title: '本心', airDate: '2026-10-15' },
      ],
    }
    const nf: LibraryCluster = {
      clusterKey: 'nf-s2', title: 'The.Ramparts.of.Ice', season: 2, episodeCount: 1, confidence: 0.9,
      matched: { anilistId: 213805, title: '冰之城墙 第二季' },
      groups: [{ groupKey: '__root__/s02e01', label: 's02e01', sortMode: 'episode', items: [
        { fileId: 's02e01', fileName: 'The.Ramparts.of.Ice.S02E01.mkv', episode: 1, kind: 'main', resolution: '1080p', sizeBytes: 100, progress: { positionSec: 1400, durationSec: 1440, completed: true } },
      ] }],
    }
    const sweet: LibraryCluster = {
      clusterKey: 'sweet-s2', title: 'Koori no Jouheki', season: null, episodeCount: 2, confidence: 0.9,
      matched: { anilistId: 213805, title: '冰之城墙 第二季' },
      groups: [{ groupKey: '__root__/ep16', label: 'ep16', sortMode: 'episode', items: [
        { fileId: 'koori-16', fileName: '[SweetSub] Koori no Jouheki - 16.mkv', episode: 16, kind: 'main', resolution: '1080p', group: 'SweetSub', sizeBytes: 100, progress: null },
        { fileId: 'koori-17', fileName: '[SweetSub] Koori no Jouheki - 17.mp4', episode: 17, kind: 'main', resolution: '1080p', group: 'SweetSub', sizeBytes: 100, progress: null },
      ] }],
    }
    vi.mocked(fetchLibrary).mockResolvedValue(withClusters(nf, sweet))
    vi.mocked(fetchEpisodeOffset).mockResolvedValue({ known: true, offset: 14, ruleOffsets: [14] })
    const reported = vi.fn()
    const { container, unmount } = await mount(<MediaPlayButton media={s2Media} inline onPrimaryChange={reported} />)

    expect(episodeRows(container).map(accessibleName)).toEqual([
      '播放第 01 集：曇雨天（已看完）',
      '播放第 02 集：走走停停（接下来）',
      '播放第 03 集：本心（未看）',
    ])
    expect(container.textContent).not.toContain('库里没有')
    expect(container.querySelector('.episode-toolbar-stat')?.textContent).toBe('已看 1 · 已入库 3 / 13')
    const primary = reported.mock.lastCall?.[0]
    expect(primary).toMatchObject({ label: '播放第 2 集', busy: false })
    await act(async () => primary.play())
    expect(playFile).toHaveBeenCalledExactlyOnceWith('koori-16')
    await unmount()
  })

  it('自动续播跳过片头和花絮，并在无进度时按实际集号播放', () => {
    expect(nextLibraryEpisode(cluster)?.fileId).toBe('ep2')
    const fresh = { ...cluster, groups: cluster.groups.map(group => ({ ...group, items: group.items.map(item => ({ ...item, progress: null })) })) }
    expect(nextLibraryEpisode(fresh)?.fileId).toBe('ep1')
    expect(nextLibraryEpisode({ ...cluster, groups: [{ ...cluster.groups[0]!, items: [cluster.groups[0]!.items[0]!] }] })).toBeUndefined()
  })

  it('自动确认关联超时：不阻塞播放、给出明确超时提示且不误报「无法连接到后端」', async () => {
    vi.useFakeTimers()
    try {
      vi.mocked(fetchLibrary).mockResolvedValue(withClusters({ ...cluster, matched: { anilistId: 900, title: '目录里的作品名' } }))
      vi.mocked(setAssociation).mockImplementationOnce((_key, _change, options) => new Promise((_resolve, reject) => {
        options?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
      }))
      const { container, unmount } = await mount(<MediaPlayButton media={media} inline />)
      const playPromise = press(container, '继续观看 第 02 集')
      await act(async () => {
        await vi.advanceTimersByTimeAsync(4100)
      })
      await playPromise
      expect(playFile).toHaveBeenCalledExactlyOnceWith('ep2')
      expect(container.textContent).toContain('等待作品目录超时')
      expect(container.textContent).not.toContain('无法连接到 tomoru 后端')
      await unmount()
    } finally {
      vi.useRealTimers()
    }
  })
})
