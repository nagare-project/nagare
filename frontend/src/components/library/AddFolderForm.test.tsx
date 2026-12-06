// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../lib/api'
import type { AddFolderData, DirListing, PickDirResult } from '../../lib/endpoints'
import { mount } from '../../test/harness'

const endpoints = vi.hoisted(() => ({
  browseDirs: vi.fn(),
  pickDir: vi.fn(),
}))
vi.mock('../../lib/endpoints', () => endpoints)

import { AddFolderForm } from './AddFolderForm'

const ADD_RESULT: AddFolderData = {
  folder: { id: 'f-1', path: '/Volumes/Anime', addedAt: 1_756_500_000 },
  stats: { videos: 24, clusters: 2 },
}

const mounted: Array<() => Promise<void>> = []

async function mountForm(onAdd = vi.fn<(path: string) => Promise<AddFolderData>>().mockResolvedValue(ADD_RESULT)) {
  const result = await mount(<AddFolderForm onAdd={onAdd} platform="darwin" />)
  mounted.push(result.unmount)
  return { ...result, onAdd }
}

function button(container: HTMLElement, text: string): HTMLButtonElement {
  const found = Array.from(container.querySelectorAll('button')).find((b) => b.textContent === text)
  if (found === undefined) throw new Error(`找不到按钮「${text}」`)
  return found
}

beforeEach(() => {
  endpoints.browseDirs.mockResolvedValue({ path: '', parent: '', dirs: [], truncated: false } satisfies DirListing)
  endpoints.pickDir.mockResolvedValue({ supported: false, cancelled: false } satisfies PickDirResult)
})

afterEach(async () => {
  while (mounted.length > 0) await mounted.pop()?.()
  vi.resetAllMocks()
  vi.restoreAllMocks()
})

describe('AddFolderForm · 原生文件夹选择器与回退', () => {
  it('原生选择器选定目录后立刻提交添加、展示扫描结果并清空输入框', async () => {
    endpoints.pickDir.mockResolvedValueOnce({
      supported: true,
      cancelled: false,
      path: '/Volumes/Anime',
    } satisfies PickDirResult)

    const { container, onAdd } = await mountForm()
    await act(async () => {
      button(container, '浏览…').click()
    })

    expect(endpoints.pickDir).toHaveBeenCalledExactlyOnceWith({ prompt: '选择媒体库文件夹' })
    expect(onAdd).toHaveBeenCalledExactlyOnceWith('/Volumes/Anime')
    expect(container.querySelector('.folder-browser')).toBeNull()
    expect(container.querySelector<HTMLInputElement>('input[name="path"]')?.value).toBe('')
    expect(container.querySelector('[role="status"]')?.textContent).toContain('已添加 · 24 个视频 / 2 部作品')
  })

  it('原生选择器取消时不提交、不展开内嵌浏览', async () => {
    endpoints.pickDir.mockResolvedValueOnce({ supported: true, cancelled: true } satisfies PickDirResult)

    const { container, onAdd } = await mountForm()
    await act(async () => {
      button(container, '浏览…').click()
    })

    expect(onAdd).not.toHaveBeenCalled()
    expect(container.querySelector('.folder-browser')).toBeNull()
  })

  it('原生选择器 409 冲突时提示错误且不展开内嵌浏览；其他错误回退到内嵌浏览', async () => {
    endpoints.pickDir
      .mockRejectedValueOnce(new ApiError('文件夹选择窗口已打开，请先完成或取消当前选择', 409))
      .mockRejectedValueOnce(new ApiError('不支持', 404))

    const { container } = await mountForm()
    const browse = button(container, '浏览…')

    await act(async () => {
      browse.click()
    })
    expect(container.querySelector('.result--err[role="status"]')?.textContent).toBe(
      '文件夹选择窗口已打开，请先完成或取消当前选择',
    )
    expect(container.querySelector('.folder-browser')).toBeNull()

    await act(async () => {
      browse.click()
    })
    expect(container.querySelector('.folder-browser')).not.toBeNull()
  })

  it('不支持原生选择器时回退到内嵌 FolderBrowser，选定后提交并收起面板还回焦点', async () => {
    endpoints.browseDirs
      .mockResolvedValueOnce({
        path: '',
        parent: '',
        dirs: [{ name: '影片', path: '/Users/you/Movies' }],
        truncated: false,
      } satisfies DirListing)
      .mockResolvedValueOnce({
        path: '/Users/you/Movies',
        parent: '/Users/you',
        dirs: [],
        truncated: false,
      } satisfies DirListing)

    const { container, onAdd } = await mountForm()
    const browse = button(container, '浏览…')

    await act(async () => {
      browse.click()
    })
    expect(container.querySelector('.folder-browser')).not.toBeNull()
    expect(browse.getAttribute('aria-expanded')).toBe('true')

    const item = Array.from(container.querySelectorAll<HTMLButtonElement>('.folder-browser-item')).find((b) =>
      b.textContent?.includes('影片'),
    )!
    await act(async () => {
      item.click()
    })
    await act(async () => {
      button(container, '添加这个文件夹').click()
    })

    expect(onAdd).toHaveBeenCalledExactlyOnceWith('/Users/you/Movies')
    expect(container.querySelector('.folder-browser')).toBeNull()
    expect(document.activeElement).toBe(browse)
  })

  it('原生选择器进行中连点「浏览…」不重复发起请求', async () => {
    let finish: (res: PickDirResult) => void = () => {}
    endpoints.pickDir.mockImplementation(
      () => new Promise<PickDirResult>((resolve) => { finish = resolve }),
    )

    const { container } = await mountForm()
    const browse = button(container, '浏览…')
    await act(async () => {
      browse.click()
      browse.click()
    })
    expect(endpoints.pickDir).toHaveBeenCalledTimes(1)
    expect(browse.getAttribute('aria-disabled')).toBe('true')

    await act(async () => {
      finish({ supported: true, cancelled: true })
    })
    expect(browse.getAttribute('aria-disabled')).toBeNull()
  })
})
