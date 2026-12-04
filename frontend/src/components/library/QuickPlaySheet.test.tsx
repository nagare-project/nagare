// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchEpisodeOffset } from '../../lib/episodeOffset'
import type { LibraryCluster, LibraryItem } from '../../lib/endpoints'
import { groupSeries } from '../../lib/librarySeries'
import type { LibrarySeries } from '../../lib/librarySeries'
import { mount } from '../../test/harness'
import { getAllByRole, getByRole, getByText, queryByRole } from '../../test/queries'
import { QuickPlaySheet } from './QuickPlaySheet'

vi.mock('../../lib/episodeOffset', async (original) => ({
  ...(await original<typeof import('../../lib/episodeOffset')>()),
  fetchEpisodeOffset: vi.fn(),
}))

function makeItem(fileId: string, episode: number | null, overrides: Partial<LibraryItem> = {}): LibraryItem {
  return {
    fileId,
    fileName: episode === null ? `${fileId}.mkv` : `[Sub] Show - ${String(episode).padStart(2, '0')}.mkv`,
    episode,
    kind: 'main',
    resolution: '1080p',
    sizeBytes: 1_000_000_000,
    progress: null,
    ...overrides,
  }
}

function makeCluster(clusterKey: string, items: LibraryItem[], overrides: Partial<LibraryCluster> = {}): LibraryCluster {
  return {
    clusterKey,
    title: '葬送的芙莉莲',
    season: 1,
    confidence: 0.96,
    episodeCount: items.length,
    cover: '/art/cap/frieren',
    matched: { anilistId: 182255, title: '葬送的芙莉莲' },
    groups: [{ groupKey: 'main', label: '正片', sortMode: 'episode', items }],
    ...overrides,
  }
}

function makeSeries(clusters: LibraryCluster[]): LibrarySeries {
  return groupSeries(clusters)[0]!
}

const origShowModal = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, 'showModal')
const origClose = Object.getOwnPropertyDescriptor(HTMLDialogElement.prototype, 'close')

beforeEach(() => {
  vi.mocked(fetchEpisodeOffset).mockReset().mockResolvedValue({ known: false, offset: 0 })
  Object.defineProperty(HTMLDialogElement.prototype, 'showModal', {
    configurable: true,
    value: function (this: HTMLDialogElement) {
      this.setAttribute('open', '')
    },
  })
  Object.defineProperty(HTMLDialogElement.prototype, 'close', {
    configurable: true,
    value: function (this: HTMLDialogElement) {
      if (!this.open) return
      this.removeAttribute('open')
      this.dispatchEvent(new Event('close'))
    },
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
  if (origShowModal) Object.defineProperty(HTMLDialogElement.prototype, 'showModal', origShowModal)
  else Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal')
  if (origClose) Object.defineProperty(HTMLDialogElement.prototype, 'close', origClose)
  else Reflect.deleteProperty(HTMLDialogElement.prototype, 'close')
})

describe('QuickPlaySheet', () => {
  it('打开与关闭（关闭按钮、Esc、遮罩点击、拖选不误关）并把焦点还给触发按钮', async () => {
    const opener = document.createElement('button')
    opener.textContent = '葬送的芙莉莲'
    document.body.appendChild(opener)
    opener.focus()

    const series = makeSeries([
      makeCluster('c1', [makeItem('f1', 1), makeItem('f2', 2)]),
    ])
    const onClose = vi.fn()
    const onPlay = vi.fn().mockResolvedValue(undefined)

    const { container, rerender, unmount } = await mount(
      <QuickPlaySheet
        series={series}
        opener={opener}
        activeFileId={null}
        pendingFileId={null}
        onPlay={onPlay}
        onClose={onClose}
      />,
    )

    const dialog = getByRole(container, 'dialog', { name: '葬送的芙莉莲' }) as HTMLDialogElement
    expect(dialog.open).toBe(true)

    // 1. 点击关闭按钮，关闭并还原焦点
    await act(async () => {
      getByRole(dialog, 'button', { name: '关闭' }).click()
    })
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(dialog.open).toBe(false)
    expect(document.activeElement).toBe(opener)

    // 重开：先置 null 再设回 series
    await rerender(
      <QuickPlaySheet series={null} opener={null} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    await rerender(
      <QuickPlaySheet series={series} opener={opener} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    expect(dialog.open).toBe(true)

    // 2. 输入法组字中 Esc 不关；普通 Esc 关闭并还原焦点
    await act(async () => {
      dialog.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', isComposing: true, bubbles: true }))
    })
    expect(dialog.open).toBe(true)
    await act(async () => {
      dialog.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(onClose).toHaveBeenCalledTimes(2)
    expect(dialog.open).toBe(false)
    expect(document.activeElement).toBe(opener)

    // 重开验证遮罩点击
    await rerender(
      <QuickPlaySheet series={null} opener={null} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    await rerender(
      <QuickPlaySheet series={series} opener={opener} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    vi.spyOn(dialog, 'getBoundingClientRect').mockReturnValue({
      left: 100, right: 500, top: 100, bottom: 500, width: 400, height: 400, x: 100, y: 100, toJSON: () => ({}),
    })

    // 3. 在弹窗内部按下、拖到遮罩松手不关闭
    await act(async () => {
      dialog.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true, clientX: 200, clientY: 200 }))
      dialog.dispatchEvent(new MouseEvent('click', { bubbles: true, clientX: 20, clientY: 20 }))
    })
    expect(dialog.open).toBe(true)

    // 4. 按下与松开都在遮罩上 -> 关闭并还原焦点
    await act(async () => {
      dialog.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true, clientX: 20, clientY: 20 }))
      dialog.dispatchEvent(new MouseEvent('click', { bubbles: true, clientX: 20, clientY: 20 }))
    })
    expect(onClose).toHaveBeenCalledTimes(3)
    expect(dialog.open).toBe(false)
    expect(document.activeElement).toBe(opener)

    await unmount()
    opener.remove()
  })

  it('主按钮与剧集芯片状态正确：未开始 / 在看 / 已看完 / 正在播放 / 多版本，点击即播并关闭', async () => {
    // 在看：第 1 集已看完，第 2 集看到一半，第 3 集未看，第 3 集同时有第二个版本
    const c1 = makeCluster('c1', [
      makeItem('f1', 1, { progress: { positionSec: 1420, durationSec: 1420, completed: true } }),
      makeItem('f2', 2, { progress: { positionSec: 500, durationSec: 1420, completed: false } }),
      makeItem('f3', 3),
    ])
    const c2 = makeCluster('c2', [makeItem('f3-alt', 3)], { cover: undefined })
    const series = makeSeries([c1, c2])
    const onClose = vi.fn()
    const onPlay = vi.fn().mockResolvedValue(undefined)

    const { container, rerender, unmount } = await mount(
      <QuickPlaySheet series={series} activeFileId="f1" pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )

    const dialog = getByRole(container, 'dialog', { name: '葬送的芙莉莲' })
    expect(getByText(dialog, '3 集')).toBeDefined()
    expect(getByText(dialog, '已看 1 / 3')).toBeDefined()
    expect(getByText(dialog, '2 个版本')).toBeDefined()

    const primary = getByRole(dialog, 'button', { name: '继续播放第 02 集' })
    const detailLink = getByRole(dialog, 'link', { name: '查看作品详情' })
    expect(detailLink.getAttribute('href')).toBe('/entry?id=182255')

    const chips = getAllByRole(getByRole(dialog, 'group', { name: '快速选集' }), 'button')
    expect(chips.map((c) => c.textContent)).toEqual(['01', '02', '03'])
    expect(chips[0]!.className).toContain('ep-chip--playing')
    expect(chips[0]!.getAttribute('aria-current')).toBe('true')
    expect(chips[1]!.className).toContain('ep-chip--next')

    // 点击主按钮播放第 2 集并关闭
    await act(async () => { primary.click() })
    expect(onPlay).toHaveBeenCalledExactlyOnceWith('f2')
    expect(onClose).toHaveBeenCalledTimes(1)

    // 全部已看完 -> 重播第 01 集，其余芯片带 ep-chip--watched
    const completedSeries = makeSeries([
      makeCluster('c-done', [
        makeItem('d1', 1, { progress: { positionSec: 1420, durationSec: 1420, completed: true } }),
        makeItem('d2', 2, { progress: { positionSec: 1420, durationSec: 1420, completed: true } }),
      ]),
    ])
    onPlay.mockClear()
    await rerender(
      <QuickPlaySheet series={completedSeries} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    expect(getByText(dialog, '已看完')).toBeDefined()
    expect(getByRole(dialog, 'button', { name: '重播第 01 集' })).toBeDefined()
    const doneChips = getAllByRole(getByRole(dialog, 'group', { name: '快速选集' }), 'button')
    expect(doneChips[0]!.className).toContain('ep-chip--next')
    expect(doneChips[1]!.className).toContain('ep-chip--watched')

    // 点击芯片 02 -> 播 d2
    await act(async () => { doneChips[1]!.click() })
    expect(onPlay).toHaveBeenCalledExactlyOnceWith('d2')
    await unmount()
  })

  it('支持跨季集号偏移：16..22 配合 offset 14 展示为 02..08，点击仍播放原 fileId', async () => {
    vi.mocked(fetchEpisodeOffset).mockResolvedValue({ known: true, offset: 14 })
    const items = [16, 17, 18, 19, 20, 21, 22].map((ep) => makeItem(`raw-ep-${ep}`, ep))
    const series = makeSeries([
      makeCluster('s2', items, {
        title: '第二季',
        season: 2,
        matched: { anilistId: 213805, title: '第二季' },
      }),
    ])
    const onPlay = vi.fn().mockResolvedValue(undefined)
    const onClose = vi.fn()

    const { container, unmount } = await mount(
      <QuickPlaySheet series={series} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    // 等待 fetchEpisodeOffset 微任务落地
    await act(async () => { await Promise.resolve() })

    expect(fetchEpisodeOffset).toHaveBeenCalledWith(213805, expect.any(AbortSignal))
    const dialog = getByRole(container, 'dialog', { name: '第二季' })
    expect(getByRole(dialog, 'button', { name: '播放第 02 集' })).toBeDefined()
    const chips = getAllByRole(getByRole(dialog, 'group', { name: '快速选集' }), 'button')
    expect(chips.map((c) => c.textContent)).toEqual(['02', '03', '04', '05', '06', '07', '08'])

    // 点击显示的「05」（原第 19 集），传回原始 fileId 'raw-ep-19'
    await act(async () => { chips[3]!.click() })
    expect(onPlay).toHaveBeenCalledExactlyOnceWith('raw-ep-19')
    await unmount()
  })

  it('剧场版 / 无集号单文件兜底：主按钮显示「播放」、选集芯片显示「正片」，无封面时显示「流」占位', async () => {
    const movie = makeSeries([
      makeCluster('movie', [makeItem('movie-file', null, { kind: 'movie' })], {
        title: '剧场版作品',
        season: null,
        cover: undefined,
        matched: { anilistId: 999, title: '剧场版作品' },
      }),
    ])
    const onPlay = vi.fn().mockResolvedValue(undefined)
    const onClose = vi.fn()

    const { container, unmount } = await mount(
      <QuickPlaySheet series={movie} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )

    const dialog = getByRole(container, 'dialog', { name: '剧场版作品' })
    expect(dialog.querySelector('img')).toBeNull()
    expect(dialog.querySelector('.quick-sheet-blank')?.textContent).toBe('流')
    expect(getByText(dialog, '未开始')).toBeDefined()
    expect(getByRole(dialog, 'button', { name: '播放' })).toBeDefined()
    const chips = getAllByRole(getByRole(dialog, 'group', { name: '快速选集' }), 'button')
    expect(chips.map((c) => c.textContent)).toEqual(['正片'])

    await act(async () => { chips[0]!.click() })
    expect(onPlay).toHaveBeenCalledExactlyOnceWith('movie-file')
    await unmount()
  })

  it('播放请求在途防连点；点击「查看作品详情」关闭弹窗但不把焦点拉回原按钮', async () => {
    const opener = document.createElement('button')
    document.body.appendChild(opener)
    opener.focus()

    let resolvePlay!: () => void
    const onPlay = vi.fn().mockImplementation(() => new Promise<void>((r) => { resolvePlay = r }))
    const onClose = vi.fn()
    const series = makeSeries([makeCluster('c1', [makeItem('f1', 1), makeItem('f2', 2)])])

    const { container, unmount } = await mount(
      <QuickPlaySheet series={series} opener={opener} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )

    const dialog = getByRole(container, 'dialog', { name: '葬送的芙莉莲' }) as HTMLDialogElement
    const primary = getByRole(dialog, 'button', { name: '播放第 01 集' })
    const chips = getAllByRole(getByRole(dialog, 'group', { name: '快速选集' }), 'button')

    await act(async () => {
      primary.click()
      chips[1]!.click()
    })
    expect(onPlay).toHaveBeenCalledTimes(1)
    expect(primary.getAttribute('aria-disabled')).toBe('true')
    expect(chips[1]!.getAttribute('aria-disabled')).toBe('true')
    expect(dialog.open).toBe(true)

    await act(async () => {
      resolvePlay()
      await Promise.resolve()
    })
    expect(dialog.open).toBe(false)

    // 验证查看作品详情链接点击不拉回焦点到 opener
    opener.blur()
    const otherTarget = document.createElement('div')
    otherTarget.tabIndex = 0
    document.body.appendChild(otherTarget)
    otherTarget.focus()

    const detailSeries = makeSeries([makeCluster('c2', [makeItem('f3', 1)])])
    const { container: c2, unmount: u2 } = await mount(
      <QuickPlaySheet series={detailSeries} opener={opener} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )
    const d2 = getByRole(c2, 'dialog', { name: '葬送的芙莉莲' }) as HTMLDialogElement
    const link = getByRole(d2, 'link', { name: '查看作品详情' })
    await act(async () => {
      link.addEventListener('click', (e) => e.preventDefault())
      link.click()
    })
    expect(d2.open).toBe(false)
    expect(document.activeElement).not.toBe(opener)

    await u2()
    await unmount()
    otherTarget.remove()
    opener.remove()
  })

  it('onPlay 抛错时保留弹窗并展示错误提示，不误关闭', async () => {
    const series = makeSeries([makeCluster('c1', [makeItem('f1', 1)])])
    const onPlay = vi.fn().mockRejectedValue(new Error('mpv 启动失败'))
    const onClose = vi.fn()

    const { container, unmount } = await mount(
      <QuickPlaySheet series={series} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )

    const dialog = getByRole(container, 'dialog', { name: '葬送的芙莉莲' }) as HTMLDialogElement
    await act(async () => {
      getByRole(dialog, 'button', { name: '播放第 01 集' }).click()
      await Promise.resolve()
    })
    expect(dialog.open).toBe(true)
    expect(queryByRole(dialog, 'alert')?.textContent).toBe('mpv 启动失败')
    expect(onClose).not.toHaveBeenCalled()
    await unmount()
  })

  it('旧播放请求在途时关闭并切换作品，旧请求落地不会关闭新弹窗', async () => {
    let resolveFirst!: () => void
    const onPlay = vi.fn().mockImplementationOnce(() => new Promise<void>((r) => { resolveFirst = r }))
    const onClose = vi.fn()
    const first = makeSeries([makeCluster('c1', [makeItem('f1', 1)])])
    const second = makeSeries([makeCluster('c2', [makeItem('f2', 1)], {
      title: '第二部作品',
      matched: { anilistId: 222, title: '第二部作品' },
    })])

    const { container, rerender, unmount } = await mount(
      <QuickPlaySheet series={first} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />,
    )

    const d1 = getByRole(container, 'dialog', { name: '葬送的芙莉莲' }) as HTMLDialogElement
    await act(async () => {
      getByRole(d1, 'button', { name: '播放第 01 集' }).click()
    })
    expect(onPlay).toHaveBeenCalledTimes(1)

    // 关闭并打开第二部作品
    await rerender(<QuickPlaySheet series={null} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />)
    await rerender(<QuickPlaySheet series={second} activeFileId={null} pendingFileId={null} onPlay={onPlay} onClose={onClose} />)

    const d2 = getByRole(container, 'dialog', { name: '第二部作品' }) as HTMLDialogElement
    expect(d2.open).toBe(true)

    // 旧请求 resolve，不应关掉新弹窗 d2
    await act(async () => {
      resolveFirst()
      await Promise.resolve()
    })
    expect(d2.open).toBe(true)
    await unmount()
  })

  it('多版本混用连续集号与季内集号时，按偏移换算后再合并去重计算已看集数', async () => {
    vi.mocked(fetchEpisodeOffset).mockResolvedValue({ known: true, offset: 14 })
    const cContinuous = makeCluster('c-cont', [
      makeItem('raw-15', 15, { progress: { positionSec: 1420, durationSec: 1420, completed: true } }),
      makeItem('raw-16', 16),
    ], {
      title: '版本 A',
      season: 2,
      matched: { anilistId: 213805, title: '第二季' },
    })
    const cSeason = makeCluster('c-season', [
      makeItem('s-1', 1),
      makeItem('s-2', 2),
    ], {
      title: '版本 B',
      season: 2,
      matched: { anilistId: 213805, title: '第二季' },
    })
    const series = makeSeries([cContinuous, cSeason])
    const { container, unmount } = await mount(
      <QuickPlaySheet series={series} activeFileId={null} pendingFileId={null} onPlay={vi.fn()} onClose={vi.fn()} />,
    )
    await act(async () => { await Promise.resolve() })

    const dialog = getByRole(container, 'dialog', { name: '第二季' })
    expect(getByText(dialog, '2 集')).toBeDefined()
    expect(getByText(dialog, '已看 1 / 2')).toBeDefined()
    await unmount()
  })
})
