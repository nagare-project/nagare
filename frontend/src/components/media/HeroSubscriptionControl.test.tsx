// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import * as mediaApi from '../../lib/media'
import type { CollectionData } from '../../lib/media'
import { mount } from '../../test/harness'
import { getByRole, queryByRole } from '../../test/queries'
import { CollectionProvider } from './CollectionContext'
import { HeroSubscriptionControl } from './HeroSubscriptionControl'
import type { MediaSummary } from './types'

const MEDIA: MediaSummary = {
  id: 207329,
  title: '被放逐的作弊赋予魔术师享受随心所欲的第二人生。',
  episodes: 12,
  watched: 0,
  genres: [],
}

function makeCollection(overrides?: Partial<CollectionData>): CollectionData {
  return {
    loggedIn: true,
    entries: [],
    ...overrides,
  }
}

function makeEntry(overrides?: Partial<CollectionData['entries'][number]>): CollectionData['entries'][number] {
  return {
    anilistId: MEDIA.id,
    status: 'watching',
    currentEpisode: 8,
    score: null,
    media: {
      anilistId: MEDIA.id,
      title: MEDIA.title,
      episodes: MEDIA.episodes,
      genres: [],
    },
    ...overrides,
  }
}

afterEach(() => {
  vi.restoreAllMocks()
})

describe('HeroSubscriptionControl', () => {
  it('未登录时不渲染任何追番控件', async () => {
    vi.spyOn(mediaApi, 'fetchCollection').mockResolvedValue(makeCollection({ loggedIn: false }))
    const { container, unmount } = await mount(
      <CollectionProvider>
        <HeroSubscriptionControl media={MEDIA} />
      </CollectionProvider>,
    )
    expect(container.textContent).toBe('')
    await unmount()
  })

  it('未追番时显示「+ 添加到列表」，点击直接保存为在看', async () => {
    const fetchSpy = vi.spyOn(mediaApi, 'fetchCollection')
    fetchSpy.mockResolvedValueOnce(makeCollection({ entries: [] }))
    fetchSpy.mockResolvedValueOnce(makeCollection({ entries: [makeEntry({ currentEpisode: 0 })] }))
    const saveSpy = vi.spyOn(mediaApi, 'saveCollection').mockResolvedValue(makeEntry({ currentEpisode: 0 }))

    const { container, unmount } = await mount(
      <CollectionProvider>
        <HeroSubscriptionControl media={MEDIA} />
      </CollectionProvider>,
    )
    const addBtn = getByRole(container, 'button', { name: '+ 添加到列表' })
    expect(addBtn.className).toContain('hero-btn--heavy')

    await act(async () => {
      addBtn.click()
    })

    expect(saveSpy).toHaveBeenCalledWith(MEDIA.id, { status: 'watching', progress: 0, score: null })
    expect(getByRole(container, 'combobox', { name: '观看状态' })).toBeDefined()
    expect(container.textContent).toContain('已看')
    expect(container.textContent).toContain('0/12')
    await unmount()
  })

  it('已追番时支持切换状态、弹出选分条打分与清除评分、以及移除', async () => {
    let current = makeCollection({ entries: [makeEntry({ status: 'watching', currentEpisode: 8, score: null })] })
    vi.spyOn(mediaApi, 'fetchCollection').mockImplementation(async () => current)
    const saveSpy = vi.spyOn(mediaApi, 'saveCollection').mockImplementation(async (_id, edit) => {
      const saved = makeEntry({ status: edit.status, currentEpisode: edit.progress, score: edit.score })
      current = makeCollection({ entries: [saved] })
      return saved
    })
    const deleteSpy = vi.spyOn(mediaApi, 'deleteCollection').mockImplementation(async () => {
      current = makeCollection({ entries: [] })
      return { deleted: true }
    })

    const { container, unmount } = await mount(
      <CollectionProvider>
        <HeroSubscriptionControl media={MEDIA} />
      </CollectionProvider>,
    )

    // 初始展示进度 8/12 与未评分按钮
    expect(container.textContent).toContain('8/12')
    const scoreBtn = getByRole(container, 'button', { name: '★ 评分' })
    expect(scoreBtn.className).not.toContain('hero-sub-score-btn--rated')

    // 点击评分弹出 1-10 分条并打 9 分
    await act(async () => {
      scoreBtn.click()
    })
    const nineBtn = getByRole(container, 'button', { name: '9' })
    await act(async () => {
      nineBtn.click()
    })
    expect(saveSpy).toHaveBeenLastCalledWith(MEDIA.id, { status: 'watching', progress: 8, score: 9 })
    const ratedBtn = getByRole(container, 'button', { name: '★ 9/10' })
    expect(ratedBtn.className).toContain('hero-sub-score-btn--rated')

    // 再次点击 9 分清除评分
    await act(async () => {
      ratedBtn.click()
    })
    await act(async () => {
      getByRole(container, 'button', { name: '9' }).click()
    })
    expect(saveSpy).toHaveBeenLastCalledWith(MEDIA.id, { status: 'watching', progress: 8, score: null })
    expect(getByRole(container, 'button', { name: '★ 评分' })).toBeDefined()

    // 切换到「看完」自动补齐总集数 12
    const select = getByRole(container, 'combobox', { name: '观看状态' }) as HTMLSelectElement
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value')?.set
      setter?.call(select, 'completed')
      select.dispatchEvent(new Event('change', { bubbles: true }))
    })
    expect(saveSpy).toHaveBeenLastCalledWith(MEDIA.id, { status: 'completed', progress: 12, score: null })
    expect(container.textContent).toContain('12/12')

    // 点击移除回到「+ 添加到列表」
    await act(async () => {
      getByRole(container, 'button', { name: '移除' }).click()
    })
    expect(deleteSpy).toHaveBeenCalledWith(MEDIA.id)
    expect(getByRole(container, 'button', { name: '+ 添加到列表' })).toBeDefined()
    expect(queryByRole(container, 'combobox', { name: '观看状态' })).toBeNull()
    await unmount()
  })

  it('按 Escape 可关闭评分弹出条，未知总集数时不显示进度条', async () => {
    const noTotal: MediaSummary = { ...MEDIA, episodes: null }
    vi.spyOn(mediaApi, 'fetchCollection').mockResolvedValue(
      makeCollection({ entries: [makeEntry({ currentEpisode: 3, score: null })] }),
    )
    const { container, unmount } = await mount(
      <CollectionProvider>
        <HeroSubscriptionControl media={noTotal} />
      </CollectionProvider>,
    )
    expect(container.querySelector('.hero-sub-progress')).toBeNull()

    await act(async () => {
      getByRole(container, 'button', { name: '★ 评分' }).click()
    })
    expect(queryByRole(container, 'group', { name: '选择评分' })).not.toBeNull()

    await act(async () => {
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    })
    expect(queryByRole(container, 'group', { name: '选择评分' })).toBeNull()
    await unmount()
  })

  it('保存失败时展示可读错误提示', async () => {
    vi.spyOn(mediaApi, 'fetchCollection').mockResolvedValue(makeCollection({ entries: [] }))
    vi.spyOn(mediaApi, 'saveCollection').mockRejectedValue(new Error('网络不可用'))

    const { container, unmount } = await mount(
      <CollectionProvider>
        <HeroSubscriptionControl media={MEDIA} />
      </CollectionProvider>,
    )
    await act(async () => {
      getByRole(container, 'button', { name: '+ 添加到列表' }).click()
    })
    expect(getByRole(container, 'alert').textContent).toContain('网络不可用')
    await unmount()
  })
})
