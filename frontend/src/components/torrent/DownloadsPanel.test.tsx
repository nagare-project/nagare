// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../lib/api'
import { getByRole } from '../../test/queries'
import { mount } from '../../test/harness'
import { installLocalStorage } from '../../test/storage'
import {
  browseDirs,
  fetchDownloads,
  fetchLibrary,
  fetchSettings,
  pickDir,
  removeDownload,
  stopDownloadSeeding,
  updateTorrentConfig,
} from '../../lib/endpoints'
import type { DirListing, DownloadTask, LibraryData, PickDirResult, SettingsData } from '../../lib/endpoints'
import { DownloadsProvider, SEEN_COMPLETED_AT_KEY } from './DownloadsContext'
import { DownloadsPanel } from './DownloadsPanel'

vi.mock('../../lib/endpoints', async original => ({
  ...await original<typeof import('../../lib/endpoints')>(),
  fetchDownloads: vi.fn(),
  removeDownload: vi.fn(),
  stopDownloadSeeding: vi.fn(),
  fetchLibrary: vi.fn(),
  fetchSettings: vi.fn(),
  updateTorrentConfig: vi.fn(),
  pickDir: vi.fn(),
  browseDirs: vi.fn(),
}))

const task = (extra: Partial<DownloadTask>): DownloadTask => ({
  id: 'a'.repeat(40),
  title: '[LoliHouse] 葬送的芙莉莲 [01-28 合集]',
  root: '/dl',
  state: 'downloading',
  addedAt: 1,
  bytesDone: 0,
  peers: 0,
  seeders: 0,
  downRate: 0,
  ...extra,
})

const SETTINGS_STUB: SettingsData = {
  version: '0.1.0',
  platform: 'darwin',
  arch: 'arm64',
  dataDir: '/data',
  logPath: '/log',
  mpv: { found: true },
  animego: { loggedIn: false, baseUrl: 'https://animego.example' },
  player: { anime4k: 'off' },
  background: { mode: 'dock' },
  torrent: {
    enabled: true,
    seeding: false,
    seedAfterDownload: true,
    trackers: ['udp://custom.invalid:80'],
    useDefaultTrackers: true,
    defaultTrackers: ['udp://default.invalid:80'],
    autoUpdateTrackers: true,
    peerFilterRuleUrl: '',
    portForwarding: true,
    listenPort: 6881,
    cacheDir: '/cache',
    cacheBytes: 0,
    downloadDir: '/Users/you/Downloads/nagare',
    downloadDirIsDefault: true,
    restartRequired: false,
    engine: 'anacrolix',
    engineFallbackReason: '',
    diagnostics: { ipv6Available: true, proxyDetected: false, proxyBypassHint: '' },
  },
}

const EMPTY_LIBRARY: LibraryData = {
  folders: [],
  clusters: [],
  continueWatching: [],
  scannedAt: null,
}

beforeEach(() => {
  vi.useFakeTimers()
  installLocalStorage()
  vi.mocked(fetchDownloads).mockReset()
  vi.mocked(removeDownload).mockReset().mockResolvedValue(undefined)
  vi.mocked(stopDownloadSeeding).mockReset()
  vi.mocked(fetchLibrary).mockReset().mockResolvedValue(EMPTY_LIBRARY)
  vi.mocked(fetchSettings).mockReset().mockResolvedValue(SETTINGS_STUB)
  vi.mocked(updateTorrentConfig).mockReset().mockResolvedValue(SETTINGS_STUB.torrent!)
  vi.mocked(pickDir).mockReset().mockResolvedValue({ supported: false, cancelled: false } satisfies PickDirResult)
  vi.mocked(browseDirs).mockReset().mockResolvedValue({ path: '', parent: '', dirs: [], truncated: false } satisfies DirListing)
})

afterEach(() => {
  vi.useRealTimers()
})

describe('磁力下载页主列表（DownloadsPanel）', () => {
  it('列出下载中、找分享者、已完成、失败任务，支持筛选与 ETA/封面匹配展示', async () => {
    vi.mocked(fetchLibrary).mockResolvedValue({
      ...EMPTY_LIBRARY,
      clusters: [
        {
          clusterKey: 'frieren',
          title: '葬送的芙莉莲',
          season: 1,
          confidence: 1,
          episodeCount: 28,
          cover: '/api/art/frieren.jpg',
          groups: [],
        },
      ],
    })
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/Users/you/Downloads/nagare',
      downloads: [
        task({
          name: '葬送的芙莉莲',
          size: 4 * 2 ** 30,
          bytesDone: 2 ** 30,
          downRate: 2 * 2 ** 20,
          peers: 12,
        }),
        task({ id: 'b'.repeat(40), state: 'metadata', title: '[老番] 某作品 01-26' }),
        task({
          id: 'c'.repeat(40),
          state: 'done',
          name: '剧场版',
          size: 3 * 2 ** 30,
          bytesDone: 3 * 2 ** 30,
          completedAt: new Date(2026, 11, 6, 14, 30).getTime(),
          paths: ['/Users/you/Downloads/nagare/剧场版.mkv'],
        }),
        task({ id: 'd'.repeat(40), state: 'failed', error: '这是私有站（PT）的种子，nagare 不下载' }),
      ],
    })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const rows = [...container.querySelectorAll('.task-row')]
    expect(container.querySelector('.dir-chip-path')?.textContent).toBe('/Users/you/Downloads/nagare')
    expect(rows).toHaveLength(4)

    // 第一条：匹配到封面，显示 7×7 状态点、进度条、百分比、速度、剩余时间、分享者
    expect(rows[0]?.querySelector('.task-thumb-img')?.getAttribute('src')).toBe('/api/art/frieren.jpg')
    expect(rows[0]?.querySelector('.task-thumb-dot')).not.toBeNull()
    expect(rows[0]?.querySelector('[role="progressbar"]')?.getAttribute('aria-valuenow')).toBe('25')
    expect(rows[0]?.querySelector('.task-pct')?.textContent).toBe('25%')
    expect(rows[0]?.textContent).toContain('剩余')
    expect(rows[0]?.textContent).toContain('分享者 12')

    // 第二条：无封面回退到状态图标块 + 正在找分享者胶囊
    expect(rows[1]?.querySelector('.task-tile')).not.toBeNull()
    expect(rows[1]?.textContent).toContain('正在找分享者')
    expect(rows[1]?.textContent).toContain('还没连上分享这个种子的人')

    // 第三条：已完成 + 完成时刻 + 路径 + 去媒体库入口
    expect(rows[2]?.textContent).toContain('完成于 14:30')
    expect(rows[2]?.textContent).toContain('/Users/you/Downloads/nagare/剧场版.mkv')
    const toLibrary = [...(rows[2]?.querySelectorAll('a') ?? [])].find((a) => a.textContent === '去媒体库')
    expect(toLibrary?.getAttribute('href')).toBe('/library')

    // 第四条：失败原因
    expect(rows[3]?.textContent).toContain('失败')
    expect(rows[3]?.textContent).toContain('私有站')

    // 分段筛选：下载中 2、已完成 1
    const activeTab = getByRole(container, 'button', { name: /^下载中/ })
    await act(async () => activeTab.click())
    expect(container.querySelectorAll('.task-row')).toHaveLength(2)

    const doneTab = getByRole(container, 'button', { name: /^已完成/ })
    await act(async () => doneTab.click())
    expect(container.querySelectorAll('.task-row')).toHaveLength(1)

    await unmount()
  })

  it('媒体库接口失败时静默回退到状态图标块，不阻断下载列表', async () => {
    vi.mocked(fetchLibrary).mockRejectedValue(new Error('library offline'))
    vi.mocked(fetchDownloads).mockResolvedValue({ dir: '/dl', downloads: [task({ size: 100, bytesDone: 50 })] })

    const { container, unmount } = await mount(<DownloadsPanel />)
    expect(container.querySelectorAll('.task-row')).toHaveLength(1)
    expect(container.querySelector('.task-tile')).not.toBeNull()
    expect(container.querySelector('[role="alert"]')).toBeNull()
    await unmount()
  })

  it('没有下载时展示空态；取消下载与清空已完成记录正常工作', async () => {
    vi.mocked(fetchDownloads).mockResolvedValueOnce({ dir: '/dl', downloads: [] })
    const empty = await mount(<DownloadsPanel />)
    expect(empty.container.textContent).toContain('还没有下载任务')
    expect(empty.container.querySelector('.downloads-toolbar')).toBeNull()
    await empty.unmount()

    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({
        dir: '/dl',
        downloads: [
          task({ id: 'a'.repeat(40), size: 10, bytesDone: 5 }),
          task({ id: 'c'.repeat(40), state: 'done', name: '第一部' }),
        ],
      })
      .mockResolvedValueOnce({
        dir: '/dl',
        downloads: [task({ id: 'c'.repeat(40), state: 'done', name: '第一部' })],
      })
      .mockResolvedValue({ dir: '/dl', downloads: [] })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const cancel = getByRole(container, 'button', { name: /^取消并删除已下载部分：/ })
    await act(async () => cancel.click())
    expect(removeDownload).toHaveBeenCalledWith('a'.repeat(40))
    expect(container.querySelectorAll('.task-row')).toHaveLength(1)

    const clearDone = getByRole(container, 'button', { name: '清空已完成记录' })
    await act(async () => clearDone.click())
    expect(removeDownload).toHaveBeenCalledWith('c'.repeat(40))
    expect(container.querySelector('.task-row')).toBeNull()
    await unmount()
  })

  it('点页头「更改」：原生选择器选定后保存配置并刷新；不支持时展开内嵌 FolderBrowser', async () => {
    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/Users/you/Downloads/nagare', downloads: [] })
      .mockResolvedValue({ dir: '/Volumes/SSD/Anime', downloads: [] })
    vi.mocked(pickDir).mockResolvedValueOnce({
      supported: true,
      cancelled: false,
      path: '/Volumes/SSD/Anime',
    } satisfies PickDirResult)

    const { container, unmount } = await mount(<DownloadsPanel />)
    await act(async () => getByRole(container, 'button', { name: '更改' }).click())

    expect(pickDir).toHaveBeenCalledExactlyOnceWith({
      initialDir: '/Users/you/Downloads/nagare',
      prompt: '选择下载目录',
    })
    expect(fetchSettings).toHaveBeenCalledTimes(1)
    expect(updateTorrentConfig).toHaveBeenCalledExactlyOnceWith({
      seeding: false,
      portForwarding: true,
      listenPort: 6881,
      trackers: ['udp://custom.invalid:80'],
      useDefaultTrackers: true,
      downloadDir: '/Volumes/SSD/Anime',
    })
    expect(container.querySelector('.dir-chip-path')?.textContent).toBe('/Volumes/SSD/Anime')

    // 再次点击，这次返回 409 报错
    vi.mocked(pickDir).mockRejectedValueOnce(new ApiError('文件夹选择窗口已打开，请先完成或取消当前选择', 409))
    await act(async () => getByRole(container, 'button', { name: '更改' }).click())
    expect(container.querySelector('[role="alert"]')?.textContent).toBe('文件夹选择窗口已打开，请先完成或取消当前选择')
    expect(container.querySelector('.folder-browser')).toBeNull()

    // 再次点击，这次不支持原生选择器 -> 展开内嵌目录浏览并选定保存
    vi.mocked(pickDir).mockResolvedValueOnce({ supported: false, cancelled: false } satisfies PickDirResult)
    vi.mocked(browseDirs)
      .mockResolvedValueOnce({
        path: '',
        parent: '',
        dirs: [{ name: '下载', path: '/Users/you/Downloads' }],
        truncated: false,
      })
      .mockResolvedValueOnce({
        path: '/Users/you/Downloads',
        parent: '/Users/you',
        dirs: [],
        truncated: false,
      })

    await act(async () => getByRole(container, 'button', { name: '更改' }).click())
    expect(container.querySelector('.folder-browser')).not.toBeNull()
    const item = container.querySelector<HTMLButtonElement>('.folder-browser-item')!
    await act(async () => item.click())
    await act(async () => getByRole(container, 'button', { name: '选择这个文件夹' }).click())

    expect(updateTorrentConfig).toHaveBeenLastCalledWith(
      expect.objectContaining({ downloadDir: '/Users/you/Downloads' }),
    )
    expect(container.querySelector('.folder-browser')).toBeNull()
    await unmount()
  })

  it('独立挂载且有下载中任务时每 2 秒刷新一次', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({ dir: '/dl', downloads: [task({})] })
    const { unmount } = await mount(<DownloadsPanel />)
    expect(fetchDownloads).toHaveBeenCalledTimes(1)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000)
    })
    expect(fetchDownloads).toHaveBeenCalledTimes(2)
    await unmount()
  })

  it('挂在 DownloadsProvider 内时标出「刚完成」胶囊并在进入时清零未读', async () => {
    window.localStorage.setItem(SEEN_COMPLETED_AT_KEY, '1000')
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/dl',
      downloads: [
        task({ id: 'c'.repeat(40), state: 'done', name: '刚下完的新番', completedAt: 5000 }),
      ],
    })

    const { container, unmount } = await mount(
      <DownloadsProvider>
        <DownloadsPanel />
      </DownloadsProvider>,
    )
    expect(container.querySelector('.task-pill--recent')?.textContent).toBe('刚完成')
    expect(window.localStorage.getItem(SEEN_COMPLETED_AT_KEY)).toBe('5000')
    await unmount()
  })

  it('renders v2 paused and blocked committing controls from capability flags', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/downloads',
      downloads: [
        task({
          id: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
          title: 'Paused Show',
          state: 'downloading',
          phase: 'paused',
          canPause: false,
          canResume: true,
          canSelect: true,
          selectionRev: 1,
          size: 1000,
          bytesDone: 500,
        }),
        task({
          id: 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',
          title: 'Blocked Commit Show',
          state: 'downloading',
          phase: 'committing',
          errorCode: 'ERR_TARGET_CONFLICT',
          canPause: false,
          canResume: true,
          canSelect: false,
          size: 1000,
          bytesDone: 1000,
        }),
      ],
    })
    vi.mocked(fetchLibrary).mockResolvedValue({ folders: [], clusters: [], continueWatching: [], scannedAt: 0 } as LibraryData)

    const { container, unmount } = await mount(<DownloadsPanel />)
    await act(async () => { await Promise.resolve() })
    const text = container.textContent ?? ''
    expect(text).toContain('已暂停')
    expect(text).toContain('继续')
    expect(text).toContain('选集')
    expect(text).toContain('入库受阻')
    expect(text).toContain('重试入库')
    expect(text).not.toContain('100%')
    await unmount()
  })

  it('displays labels for ERR_ENGINE_ERROR and ERR_SOURCE_CORRUPT', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/downloads',
      downloads: [
        task({
          id: '1'.repeat(40),
          title: 'Engine Error Show',
          state: 'failed',
          errorCode: 'ERR_ENGINE_ERROR',
        }),
        task({
          id: '2'.repeat(40),
          title: 'Source Corrupt Show',
          state: 'failed',
          errorCode: 'ERR_SOURCE_CORRUPT',
        }),
      ],
    })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const rows = [...container.querySelectorAll('.task-row')]
    expect(rows[0]?.querySelector('.task-error')?.textContent).toBe('下载引擎遇到异常，请重试或重新添加')
    expect(rows[1]?.querySelector('.task-error')?.textContent).toBe('任务源数据已损坏，请删除后重新添加')
    await unmount()
  })

  it('renders 校验中 pill only when phase is checking (not paused or committing)', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/downloads',
      downloads: [
        task({
          id: '1'.repeat(40),
          title: 'Checking Show',
          state: 'downloading',
          phase: 'checking',
        }),
        task({
          id: '2'.repeat(40),
          title: 'Paused Show',
          state: 'downloading',
          phase: 'paused',
        }),
        task({
          id: '3'.repeat(40),
          title: 'Committing Show',
          state: 'downloading',
          phase: 'committing',
        }),
      ],
    })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const rows = [...container.querySelectorAll('.task-row')]
    const checkingPill = rows[0]?.querySelector('.task-pill.task-pill--warn')
    expect(checkingPill?.textContent).toBe('校验中')
    expect(rows[1]?.textContent).not.toContain('校验中')
    expect(rows[2]?.textContent).not.toContain('校验中')
    await unmount()
  })

  it('renders 排队中 pill and waiting hint only when phase is queued', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/downloads',
      downloads: [
        task({
          id: '1'.repeat(40),
          title: 'Queued Show',
          state: 'downloading',
          phase: 'queued',
          bytesDone: 0,
          downRate: 0,
          peers: 0,
        }),
        task({
          id: '2'.repeat(40),
          title: 'Downloading Show',
          state: 'downloading',
          phase: 'downloading',
        }),
        task({
          id: '3'.repeat(40),
          title: 'Paused Show',
          state: 'downloading',
          phase: 'paused',
        }),
      ],
    })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const rows = [...container.querySelectorAll('.task-row')]
    const queuedPill = rows[0]?.querySelector('.task-pill.task-pill--warn')
    expect(queuedPill?.textContent).toBe('排队中')
    const queuedMeta = rows[0]?.querySelector('.task-meta')?.textContent ?? ''
    expect(queuedMeta).toContain('等待其他任务完成后自动开始')
    expect(queuedMeta).not.toContain('0 B/s')
    expect(queuedMeta).not.toContain('分享者 0')
    expect(rows[0]?.querySelector('.task-pct')).toBeNull()
    expect(rows[1]?.textContent).not.toContain('排队中')
    expect(rows[2]?.textContent).not.toContain('排队中')
    await unmount()
  })

  it('shows non-empty task.error when state is not failed and errorCode is empty, but hides it when done', async () => {
    vi.mocked(fetchDownloads).mockResolvedValue({
      dir: '/downloads',
      downloads: [
        task({
          id: '1'.repeat(40),
          title: 'Downloading With Error',
          state: 'downloading',
          errorCode: '',
          error: '引擎临时异常',
        }),
        task({
          id: '2'.repeat(40),
          title: 'Done With Stale Error',
          state: 'done',
          errorCode: '',
          error: '不应显示的旧错误',
        }),
      ],
    })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const rows = [...container.querySelectorAll('.task-row')]
    expect(rows[0]?.querySelector('.task-error')?.textContent).toBe('引擎临时异常')
    expect(rows[1]?.querySelector('.task-error')).toBeNull()
    expect(rows[1]?.textContent).not.toContain('不应显示的旧错误')
    await unmount()
  })

  it('做种中任务展示「做种中」徽标、上传速率、已上传量、节点数、「停止做种」按钮与对应移除文案', async () => {
    const seedingTask = task({
      id: '5'.repeat(40),
      state: 'done',
      phase: 'done',
      name: '[ANi] 孤独摇滚！ - 01',
      size: 600 * 2 ** 20,
      bytesDone: 600 * 2 ** 20,
      completedAt: new Date(2026, 11, 6, 22, 45).getTime(),
      paths: ['/Users/you/Downloads/nagare/bocchi.mp4'],
      peers: 5,
      seeding: true,
      upRate: 1.2 * 2 ** 20,
      uploadedBytes: 420 * 2 ** 20,
      canStopSeeding: true,
    })
    const stoppedPlain = task({
      id: '6'.repeat(40),
      state: 'done',
      phase: 'done',
      name: '[桜都字幕组] 轻音少女',
      size: 1024 * 2 ** 20,
      bytesDone: 1024 * 2 ** 20,
      completedAt: new Date(2026, 11, 6, 19, 20).getTime(),
      seeding: false,
      uploadedBytes: 256 * 2 ** 20,
      canStopSeeding: false,
    })
    const afterStop: DownloadTask = {
      ...seedingTask,
      seeding: false,
      upRate: 0,
      canStopSeeding: false,
    }
    vi.mocked(stopDownloadSeeding).mockResolvedValueOnce(afterStop)
    vi.mocked(fetchDownloads)
      .mockResolvedValueOnce({ dir: '/dl', downloads: [seedingTask, stoppedPlain] })
      .mockResolvedValue({ dir: '/dl', downloads: [afterStop, stoppedPlain] })

    const { container, unmount } = await mount(<DownloadsPanel />)
    const rows = [...container.querySelectorAll('.task-row')]
    expect(rows).toHaveLength(2)

    // 做种中行
    expect(rows[0]?.querySelector('.task-pill--seeding')?.textContent).toBe('做种中')
    const seedingMeta = rows[0]?.querySelector('.task-meta')?.textContent ?? ''
    expect(seedingMeta).toContain('完成于 22:45')
    expect(seedingMeta).toContain('↑ 1.2 MB/s')
    expect(seedingMeta).toContain('已上传 420 MB')
    expect(seedingMeta).toContain('节点 5')
    const removeSeedingBtn = rows[0]?.querySelector<HTMLButtonElement>('.task-remove')
    expect(removeSeedingBtn?.getAttribute('title')).toBe('停止做种并从列表移除')
    expect(removeSeedingBtn?.getAttribute('aria-label')).toBe('停止做种并从列表移除：[ANi] 孤独摇滚！ - 01')

    // 普通已完成（曾上传过）行
    expect(rows[1]?.querySelector('.task-pill--seeding')).toBeNull()
    expect(rows[1]?.querySelector('.task-meta')?.textContent).toContain('已上传 256 MB')
    expect(rows[1]?.querySelector('.task-meta')?.textContent).not.toContain('↑')
    expect(rows[1]?.querySelector('.task-remove')?.getAttribute('title')).toBe('从列表移除')

    // 点击停止做种
    const stopBtn = getByRole(container, 'button', { name: '停止做种：[ANi] 孤独摇滚！ - 01' })
    await act(async () => stopBtn.click())
    expect(stopDownloadSeeding).toHaveBeenCalledExactlyOnceWith(seedingTask.id)
    expect(container.querySelector('.task-pill--seeding')).toBeNull()
    expect(container.querySelector('[aria-label^="停止做种："]')).toBeNull()

    await unmount()
  })

  it('清空已完成记录跳过做种中条目；仅有做种中任务时隐藏清空按钮并保持 2 秒轮询', async () => {
    const seedingOnly = task({
      id: '7'.repeat(40),
      state: 'done',
      phase: 'done',
      name: '仅做种',
      seeding: true,
      canStopSeeding: true,
    })
    vi.mocked(fetchDownloads).mockResolvedValue({ dir: '/dl', downloads: [seedingOnly] })

    const { container, unmount } = await mount(<DownloadsPanel />)
    expect(container.textContent).not.toContain('清空已完成记录')
    expect(fetchDownloads).toHaveBeenCalledTimes(1)

    await act(async () => { await vi.advanceTimersByTimeAsync(2000) })
    expect(fetchDownloads).toHaveBeenCalledTimes(2)
    await unmount()
  })

  it('停止做种失败时展示中文错误提示', async () => {
    const seedingTask = task({
      id: '8'.repeat(40),
      state: 'done',
      phase: 'done',
      name: '失败做种任务',
      seeding: true,
      canStopSeeding: true,
    })
    vi.mocked(fetchDownloads).mockResolvedValue({ dir: '/dl', downloads: [seedingTask] })
    vi.mocked(stopDownloadSeeding).mockRejectedValueOnce(new Error('引擎拒绝停止'))

    const { container, unmount } = await mount(<DownloadsPanel />)
    await act(async () => getByRole(container, 'button', { name: '停止做种：失败做种任务' }).click())
    expect(container.querySelector('[role="alert"]')?.textContent).toBe('引擎拒绝停止')
    expect(container.querySelector('.task-pill--seeding')).not.toBeNull()
    await unmount()
  })
})
