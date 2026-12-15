// @vitest-environment jsdom
import { act } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { ContinueItem, PosterTones } from '../../lib/endpoints'
import { mount } from '../../test/harness'
import { getAllByRole, getByRole, getByText, queryByRole } from '../../test/queries'
import { ContinueSection, MAX_CONTINUE, continueMeta } from './ContinueSection'

const ITEM: ContinueItem = {
  fileId: 'f1',
  title: '葬送的芙莉莲',
  episodeTitle: '第1话 冒险的终点',
  episode: 1,
  episodeCount: 28,
  cover: '/art/cap/f1',
  positionSec: 420,
  durationSec: 1400,
  updatedAt: 1_788_000_000_000,
}

const ITEM_2: ContinueItem = {
  fileId: 'f2',
  title: '冰之城墙 第二季',
  episodeTitle: '走走停停',
  episode: 2,
  episodeCount: 13,
  cover: '/art/cap/f2',
  positionSec: 448,
  durationSec: 1400,
  updatedAt: 1_788_000_000_100,
}

const ITEM_3: ContinueItem = {
  fileId: 'f3',
  title: '咒术回战 死灭回游 前篇',
  episodeTitle: '东京第1结界',
  episode: 7,
  episodeCount: 12,
  cover: '/art/cap/f3',
  positionSec: 756,
  durationSec: 1400,
  updatedAt: 1_788_000_000_200,
}

const TONES: PosterTones = { hue: 30, tone: '#e0b49a', quiet: '#c29a82', mid: '#8a6450', low: '#2b1d15', onTone: '#120a06' }

/** 卡片本身就是按钮（无嵌套按钮），名字以「继续播放 作品名」开头 */
const card = (container: HTMLElement, title = ITEM.title) => getByRole(container, 'button', { name: new RegExp(`^继续播放 ${title}`) })

describe('ContinueSection', () => {
  it('没有在看的条目时整块不渲染', async () => {
    const { container, unmount } = await mount(
      <ContinueSection items={[]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    expect(queryByRole(container, 'region', { name: '继续观看' })).toBeNull()
    expect(container.textContent).toBe('')
    await unmount()
  })

  it('1 条时渲染单卡主舞台（.cont-stage--single + .cont-hero），无右栏堆叠且不嵌套按钮', async () => {
    const { container, unmount } = await mount(
      <ContinueSection items={[ITEM]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    const section = getByRole(container, 'region', { name: '继续观看' })
    expect(getByRole(section, 'heading', { level: 2 }).textContent).toBe('继续观看')

    const stage = section.querySelector('.cont-stage')
    expect(stage?.classList.contains('cont-stage--single')).toBe(true)
    expect(section.querySelector('.cont-stack')).toBeNull()
    expect(section.querySelectorAll('.cont-hero')).toHaveLength(1)
    expect(section.querySelectorAll('.cont-sub')).toHaveLength(0)

    const hero = card(container)
    expect(hero.classList.contains('cont-hero')).toBe(true)
    expect(hero.querySelector('button')).toBeNull()
    expect(hero.querySelector('.cont-hero-meta')?.textContent?.trim()).toBe('第 01 集 · 第1话 冒险的终点 · 还剩 16 分钟')
    expect(hero.querySelector('.cont-hero-cta')?.textContent).toBe('继续播放')

    // 进度条只是视觉：420 / 1400 = 30%
    const widths = [...hero.querySelectorAll<HTMLElement>('[aria-hidden="true"] [style]')].map((el) => el.style.width).filter(Boolean)
    expect(widths).toEqual(['30%'])
    await unmount()
  })

  it('2 条时渲染左主卡 + 右侧 1 张堆叠卡，点击分别回调对应 fileId', async () => {
    const onPlay = vi.fn()
    const { container, unmount } = await mount(
      <ContinueSection items={[ITEM, ITEM_2]} onPlay={onPlay} activeFileId={null} pendingFileId={null} />,
    )
    const stage = container.querySelector('.cont-stage')
    expect(stage?.classList.contains('cont-stage--single')).toBe(false)
    expect(container.querySelectorAll('.cont-hero')).toHaveLength(1)
    expect(container.querySelectorAll('.cont-stack .cont-sub')).toHaveLength(1)

    const sub = card(container, ITEM_2.title)
    expect(sub.classList.contains('cont-sub')).toBe(true)
    expect(sub.querySelector('.cont-sub-meta')?.textContent?.trim()).toBe('第 02 集 · 还剩 16 分钟')

    await act(async () => card(container, ITEM.title).click())
    await act(async () => sub.click())
    expect(onPlay).toHaveBeenNthCalledWith(1, 'f1')
    expect(onPlay).toHaveBeenNthCalledWith(2, 'f2')
    await unmount()
  })

  it('3 条时渲染左主卡 + 右侧 2 张堆叠卡，超过 MAX_CONTINUE 条截断', async () => {
    expect(MAX_CONTINUE).toBe(3)
    const fourth: ContinueItem = { ...ITEM, fileId: 'f4', title: '第 4 部作品' }
    const { container, unmount } = await mount(
      <ContinueSection items={[ITEM, ITEM_2, ITEM_3, fourth]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    expect(getAllByRole(container, 'button')).toHaveLength(3)
    expect(container.querySelectorAll('.cont-hero')).toHaveLength(1)
    expect(container.querySelectorAll('.cont-stack .cont-sub')).toHaveLength(2)
    expect(container.textContent).not.toContain('第 4 部作品')
    await unmount()
  })

  it('时长未知或集号缺失时 continueMeta 正常退化', () => {
    expect(continueMeta({ ...ITEM, durationSec: 0 })).toBe('第 01 集')
    expect(continueMeta({ ...ITEM, episode: null })).toBe('还剩 16 分钟')
  })

  it('请求在途时不可用（aria-disabled，焦点留在卡片上），防连点', async () => {
    const onPlay = vi.fn()
    const { container, unmount } = await mount(
      <ContinueSection items={[ITEM, ITEM_2]} onPlay={onPlay} activeFileId={null} pendingFileId="f2" />,
    )
    const btn = card(container, ITEM_2.title) as HTMLButtonElement
    expect(btn.getAttribute('aria-disabled')).toBe('true')
    expect(btn.disabled).toBe(false)
    await act(async () => btn.click())
    expect(onPlay).not.toHaveBeenCalled()
    await unmount()
  })

  it('正在播放的那条：主卡与副卡均标出「（正在播放）」，主卡 CTA 变为「正在播放」', async () => {
    const heroActive = await mount(
      <ContinueSection items={[ITEM, ITEM_2]} onPlay={vi.fn()} activeFileId="f1" pendingFileId={null} />,
    )
    const heroBtn = card(heroActive.container, ITEM.title)
    expect(heroBtn.classList.contains('cont-hero--active')).toBe(true)
    expect(heroBtn.textContent).toContain('（正在播放）')
    expect(heroBtn.querySelector('.cont-hero-cta')?.textContent).toBe('正在播放')
    await heroActive.unmount()

    const subActive = await mount(
      <ContinueSection items={[ITEM, ITEM_2]} onPlay={vi.fn()} activeFileId="f2" pendingFileId={null} />,
    )
    const subBtn = card(subActive.container, ITEM_2.title)
    expect(subBtn.classList.contains('cont-sub--active')).toBe(true)
    expect(subBtn.textContent).toContain('（正在播放）')
    expect(card(subActive.container, ITEM.title).querySelector('.cont-hero-cta')?.textContent).toBe('继续播放')
    await subActive.unmount()
  })

  it('海报色写在卡片按钮自身上；没有色阶时不写，落回中性值', async () => {
    const toned = await mount(
      <ContinueSection items={[{ ...ITEM, posterTones: TONES }]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    expect(card(toned.container).style.getPropertyValue('--poster-tone')).toBe('#e0b49a')
    expect(card(toned.container).style.getPropertyValue('--poster-tone-mid')).toBe('#8a6450')
    await toned.unmount()

    const plain = await mount(
      <ContinueSection items={[{ ...ITEM, posterTones: null }]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    expect(card(plain.container).getAttribute('style')).toBeNull()
    await plain.unmount()
  })

  it('封面加载失败时主卡与副卡均退回无图版式，不留破图', async () => {
    const { container, unmount } = await mount(
      <ContinueSection items={[ITEM, ITEM_2]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    const heroBtn = card(container, ITEM.title)
    const subBtn = card(container, ITEM_2.title)
    const heroImg = heroBtn.querySelector('img')
    const subImg = subBtn.querySelector('img')
    expect(heroImg?.getAttribute('src')).toBe('/art/cap/f1')
    expect(subImg?.getAttribute('src')).toBe('/art/cap/f2')

    await act(async () => {
      heroImg?.dispatchEvent(new Event('error'))
      subImg?.dispatchEvent(new Event('error'))
    })

    expect(heroBtn.querySelector('img')).toBeNull()
    expect(subBtn.querySelector('img')).toBeNull()
    expect(getByText(heroBtn, '流', { hidden: true }).getAttribute('aria-hidden')).toBe('true')
    expect(getByText(subBtn, '流', { hidden: true }).getAttribute('aria-hidden')).toBe('true')
    await unmount()
  })

  it('没有封面字段时直接走无图版式', async () => {
    const noCover: ContinueItem = { ...ITEM, cover: undefined }
    const { container, unmount } = await mount(
      <ContinueSection items={[noCover]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    expect(container.querySelector('img')).toBeNull()
    expect(getByText(card(container), '流', { hidden: true })).toBeDefined()
    await unmount()
  })

  it('同时有横幅与海报时优先显示横幅，横幅加载失败后自动回退到海报，再失败才显示无图版式', async () => {
    const withBanner: ContinueItem = { ...ITEM, banner: '/api/remote-art/banner-1' }
    const subWithBanner: ContinueItem = { ...ITEM_2, banner: '/api/remote-art/banner-2' }
    const { container, unmount } = await mount(
      <ContinueSection items={[withBanner, subWithBanner]} onPlay={vi.fn()} activeFileId={null} pendingFileId={null} />,
    )
    const heroBtn = card(container, ITEM.title)
    const subBtn = card(container, ITEM_2.title)

    const heroBanner = heroBtn.querySelector('img')
    const subBanner = subBtn.querySelector('img')
    expect(heroBanner?.getAttribute('src')).toBe('/api/remote-art/banner-1')
    expect(heroBanner?.classList.contains('cont-art-banner')).toBe(true)
    expect(subBanner?.getAttribute('src')).toBe('/api/remote-art/banner-2')
    expect(subBanner?.classList.contains('cont-art-banner')).toBe(true)

    // 主卡横幅加载失败 → 回退到竖版海报
    await act(async () => {
      heroBanner?.dispatchEvent(new Event('error'))
    })
    const heroFallback = heroBtn.querySelector('img')
    expect(heroFallback?.getAttribute('src')).toBe('/art/cap/f1')
    expect(heroFallback?.classList.contains('cont-art-banner')).toBe(false)

    // 海报也失败 → 退回无图版式
    await act(async () => {
      heroFallback?.dispatchEvent(new Event('error'))
    })
    expect(heroBtn.querySelector('img')).toBeNull()
    expect(getByText(heroBtn, '流', { hidden: true })).toBeDefined()
    await unmount()
  })
})
