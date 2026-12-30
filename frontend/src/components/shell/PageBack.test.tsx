// @vitest-environment jsdom
import { act } from 'react'
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createAppRouter } from '../../routes'
import { TOKEN_STORAGE_KEY } from '../../lib/token'
import { smokeDiscover } from '../../test/discoverFixtures'
import { mount } from '../../test/harness'
import { getByRole, queryByRole } from '../../test/queries'
import { installLocalStorage } from '../../test/storage'
import { WorkHero } from '../library/WorkHero'
import { PageBack } from './PageBack'

const SETTINGS = {
  version: '0.10.0',
  platform: 'darwin',
  arch: 'arm64',
  dataDir: '/config',
  logPath: '/config/log',
  mpv: { found: true, version: '0.38.0', path: '/usr/local/bin/mpv', source: 'path' },
  animego: { loggedIn: false, baseUrl: 'https://account.example' },
  background: { mode: 'dock' },
  player: { anime4k: 'off' },
  torrent: {
    enabled: true,
    seeding: false,
    seedAfterDownload: true,
    trackers: [],
    useDefaultTrackers: true,
    defaultTrackers: [],
    autoUpdateTrackers: true,
    peerFilterRuleUrl: '',
    portForwarding: true,
    listenPort: 6881,
    cacheDir: '/cache',
    cacheBytes: 0,
    downloadDir: '/downloads',
    downloadDirIsDefault: true,
    restartRequired: false,
    engine: 'anacrolix',
    engineFallbackReason: '',
    diagnostics: { ipv6Available: true, proxyDetected: false, proxyBypassHint: '' },
  },
}

const LIBRARY = {
  folders: [{ id: 'f1', path: '/anime', addedAt: 1 }],
  clusters: [
    {
      clusterKey: 'stardust',
      title: 'Stardust',
      season: 1,
      confidence: 0.95,
      episodeCount: 1,
      cover: '/art/stardust',
      association: { mode: 'manual', anilistId: 1001, title: '星屑的旅人', setAt: 1 },
      groups: [
        {
          groupKey: 'main',
          label: '正片',
          sortMode: 'episode',
          items: [
            {
              fileId: 'file-1',
              fileName: 'Stardust - 01.mp4',
              episode: 1,
              kind: 'main',
              resolution: '1080p',
              sizeBytes: 1024,
              stream: '/media/file-1',
              progress: null,
            },
          ],
        },
      ],
    },
  ],
  continueWatching: [],
  scannedAt: 1,
}

const ANIME_DETAIL = {
  anilistId: 1001,
  title: '星屑的旅人',
  titleRomaji: 'Stardust Traveler',
  episodes: 12,
  genres: ['奇幻'],
  format: 'TV',
  status: 'FINISHED',
}

beforeEach(() => {
  installLocalStorage()
  window.sessionStorage.setItem(TOKEN_STORAGE_KEY, '00000000000000000000000000000000')
  vi.stubGlobal('scrollTo', vi.fn())
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), 'http://localhost').pathname
      const map: Record<string, unknown> = {
        '/api/settings': SETTINGS,
        '/api/library': LIBRARY,
        '/api/sources': {
          sources: [],
          rules: {
            remoteUrl: '',
            localDir: '',
            dir: '',
            loaded: 0,
            errors: [],
            lastLoadedAt: null,
            lastSyncAt: null,
          },
        },
        '/api/source-plugin': {
          config: { enabled: false, executable: '', root: '' },
          status: { phase: 'disabled' },
          sources: [],
        },
        '/api/update': {
          enabled: false,
          current: '0.10.0',
          latest: '',
          available: false,
          url: '',
          checkedAt: null,
          error: '',
          selfUpdate: { supported: false, channel: 'unknown' },
        },
        '/api/torrent/status': {
          active: false,
          phase: 'idle',
          peers: 0,
          seeders: 0,
          downRate: 0,
          upRate: 0,
          buffered: 0,
          progress: 0,
          cacheBytes: 0,
          seeding: false,
        },
        '/api/downloads': { dir: '/downloads', downloads: [] },
        '/api/anime/1001': ANIME_DETAIL,
        '/api/anime/1001/episodes': [],
        '/api/anime/1001/episode-offset': { known: false, offset: 0 },
        '/api/discover': smokeDiscover(),
        '/api/schedule': { fetchedAt: Date.now() / 1000, airings: [] },
        '/api/seasonal': { items: [ANIME_DETAIL], fetchedAt: Date.now() / 1000, year: 2026, season: 'FALL' },
        '/api/top': { items: [ANIME_DETAIL], fetchedAt: Date.now() / 1000 },
        '/api/top/years': { years: [{ year: 2026, count: 10 }], fetchedAt: Date.now() / 1000 },
        '/api/lists': { loggedIn: false, entries: [] },
        '/api/player/status': { playing: false },
      }
      return new Response(JSON.stringify({ success: true, data: map[path] ?? {} }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  window.sessionStorage.clear()
})

async function openAt(path: string) {
  const router = createAppRouter(createMemoryHistory({ initialEntries: [path] }))
  await router.load()
  const mounted = await mount(<RouterProvider router={router} />)
  await act(async () => {})
  return { router, ...mounted }
}

describe('PageBack 与 9 个子页集成', () => {
  it('直达各深色子页：显示 3A 蓝字返回链接（size=20, strokeWidth=2.3）并按各页规则回退', async () => {
    const cases: Array<{ path: string; label: string; href: string }> = [
      { path: '/torrents', label: '返回', href: '/' },
      { path: '/settings', label: '返回', href: '/' },
      { path: '/search', label: '返回', href: '/' },
      { path: '/auto-downloader', label: '返回', href: '/' },
      { path: '/debrid', label: '返回', href: '/' },
      { path: '/extensions', label: '设置', href: '/settings#sources' },
      { path: '/watch/file-1', label: '星屑的旅人', href: '/anime/stardust' },
    ]

    for (const c of cases) {
      const { container, router, unmount } = await openAt(c.path)
      const back = container.querySelector<HTMLAnchorElement>('main .page-back')
      expect(back, c.path).not.toBeNull()
      expect(back?.textContent).toBe(c.label)
      expect(back?.getAttribute('href')).toBe(c.href)
      const svg = back?.querySelector('svg')
      expect(svg?.getAttribute('width')).toBe('20')
      expect(svg?.getAttribute('stroke-width')).toBe('2.3')

      await act(async () => {
        back?.click()
      })
      await act(async () => {})
      expect(router.state.location.href).toBe(c.href)
      await unmount()
    }
  })

  it('直达两个 Hero 作品页（/entry、/anime/$clusterKey）：返回链接位于 .work-hero-back-row 且使用 .work-hero-back', async () => {
    const entry = await openAt('/entry?id=1001')
    const entryRow = entry.container.querySelector('.work-hero-back-row')
    const entryBack = entryRow?.querySelector<HTMLAnchorElement>('.work-hero-back')
    expect(entryBack).not.toBeNull()
    expect(entryBack?.textContent).toBe('发现')
    expect(entryBack?.getAttribute('href')).toBe('/')
    expect(entryBack?.querySelector('svg')?.getAttribute('stroke-width')).toBe('2.3')
    await entry.unmount()

    const anime = await openAt('/anime/stardust')
    const animeRow = anime.container.querySelector('.work-hero-back-row')
    const animeBack = animeRow?.querySelector<HTMLAnchorElement>('.work-hero-back')
    expect(animeBack).not.toBeNull()
    expect(animeBack?.textContent).toBe('媒体库')
    expect(animeBack?.getAttribute('href')).toBe('/library')
    await anime.unmount()
  })

  it('/entry 读取失败时仍提供可返回的 .page-back 链接', async () => {
    const baseFetch = vi.mocked(fetch).getMockImplementation()!
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const path = new URL(String(input), 'http://localhost').pathname
      if (path === '/api/anime/9999') {
        return new Response(JSON.stringify({ success: false, error: '作品不存在' }), {
          status: 404,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      return baseFetch(input, init)
    })

    const { container, router, unmount } = await openAt('/entry?id=9999')
    const back = container.querySelector<HTMLAnchorElement>('.entry-fallback .page-back')
    expect(back).not.toBeNull()
    expect(back?.textContent).toBe('发现')
    expect(back?.getAttribute('href')).toBe('/')
    await act(async () => {
      back?.click()
    })
    await act(async () => {})
    expect(router.state.location.pathname).toBe('/')
    await unmount()
  })

  it('站内跳转：显示上一页中文短名，点击调用 history.back() 回到原页面', async () => {
    const { container, router, unmount } = await openAt('/library')
    const backSpy = vi.spyOn(router.history, 'back')

    await act(async () => {
      await router.navigate({ to: '/entry', search: { id: 1001 } })
    })
    await act(async () => {})

    const back = container.querySelector<HTMLAnchorElement>('.work-hero-back')
    expect(back?.textContent).toBe('媒体库')
    expect(back?.getAttribute('href')).toBe('/library')

    await act(async () => {
      back?.click()
    })
    await act(async () => {})
    expect(backSpy).toHaveBeenCalledOnce()
    expect(router.state.location.pathname).toBe('/library')
    await unmount()
  })

  it('从设置页切多个 #hash 后点返回：一步跳出设置页回到进入设置前的页面', async () => {
    const { container, router, unmount } = await openAt('/library')
    const goSpy = vi.spyOn(router.history, 'go')

    await act(async () => {
      await router.navigate({ to: '/settings' })
    })
    await act(async () => {
      await router.navigate({ to: '/settings', hash: 'player' })
    })
    await act(async () => {
      await router.navigate({ to: '/settings', hash: 'about' })
    })
    await act(async () => {})

    const back = container.querySelector<HTMLAnchorElement>('main .page-back')
    expect(back?.textContent).toBe('媒体库')

    await act(async () => {
      back?.click()
    })
    await act(async () => {})
    expect(goSpy).toHaveBeenCalledWith(-3)
    expect(router.state.location.pathname).toBe('/library')
    await unmount()
  })

  it('从本地作品页进 /watch/$fileId：返回链接保留作品名而不是泛化的「作品详情」，并弹出历史', async () => {
    const { container, router, unmount } = await openAt('/anime/stardust')
    const backSpy = vi.spyOn(router.history, 'back')

    await act(async () => {
      await router.navigate({ to: '/watch/$fileId', params: { fileId: 'file-1' } })
    })
    await act(async () => {})

    const back = container.querySelector<HTMLAnchorElement>('main .page-back')
    expect(back?.textContent).toBe('星屑的旅人')
    await act(async () => {
      back?.click()
    })
    await act(async () => {})
    expect(backSpy).toHaveBeenCalledOnce()
    expect(router.state.location.pathname).toBe('/anime/stardust')
    await unmount()
  })

  it('修饰键点击（新标签页打开）不拦截、不调用 history.back()', async () => {
    const { container, router, unmount } = await openAt('/library')
    const backSpy = vi.spyOn(router.history, 'back')
    await act(async () => {
      await router.navigate({ to: '/torrents' })
    })
    await act(async () => {})

    const back = container.querySelector<HTMLAnchorElement>('main .page-back')!
    const stopDefault = (e: Event) => e.preventDefault()
    document.addEventListener('click', stopDefault)
    try {
      await act(async () => {
        back.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, button: 0, metaKey: true }))
      })
    } finally {
      document.removeEventListener('click', stopDefault)
    }
    expect(backSpy).not.toHaveBeenCalled()
    expect(router.state.location.pathname).toBe('/torrents')
    await unmount()
  })

  it('不绑定键盘快捷键：按 Escape / Backspace / Alt+ArrowLeft 不会触发返回', async () => {
    const { router, unmount } = await openAt('/library')
    const backSpy = vi.spyOn(router.history, 'back')
    await act(async () => {
      await router.navigate({ to: '/torrents' })
    })
    await act(async () => {})

    await act(async () => {
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Backspace', bubbles: true }))
      window.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', altKey: true, bubbles: true }))
    })
    expect(backSpy).not.toHaveBeenCalled()
    expect(router.state.location.pathname).toBe('/torrents')
    await unmount()
  })

  it('一级导航页与 AppHeader 不渲染返回链接', async () => {
    for (const path of ['/', '/library', '/schedule', '/seasonal', '/top', '/lists']) {
      const { container, unmount } = await openAt(path)
      expect(container.querySelector('.page-back'), path).toBeNull()
      expect(container.querySelector('.work-hero-back'), path).toBeNull()
      const header = getByRole(container, 'banner')
      expect(queryByRole(header, 'link', { name: '返回' })).toBeNull()
      await unmount()
    }
  })
})

describe('WorkHero 返回行布局', () => {
  it('返回行位于 .work-hero-inner 顶部独立行（不在 .work-hero-text 里），无海报时同样保留', async () => {
    const withPoster = await mount(
      <WorkHero
        title="测试作品"
        meta={['TV']}
        back={<PageBack variant="hero" fallbackTo="/library" fallbackLabel="媒体库" />}
        actions={<button type="button">播放</button>}
      />,
    )
    const inner = withPoster.container.querySelector('.work-hero-inner')!
    expect(inner.firstElementChild?.className).toBe('work-hero-back-row')
    expect(withPoster.container.querySelector('.work-hero-text .work-hero-back')).toBeNull()
    expect(inner.querySelector('.work-hero-back-row .work-hero-back')?.textContent).toBe('媒体库')
    await withPoster.unmount()

    const noPoster = await mount(
      <WorkHero
        showPoster={false}
        title="未识别文件夹"
        meta={['3 集']}
        back={<PageBack variant="hero" fallbackTo="/library" fallbackLabel="媒体库" />}
        actions={<button type="button">认作品</button>}
      />,
    )
    expect(noPoster.container.querySelector('.work-hero--no-poster .work-hero-back-row .work-hero-back')?.textContent).toBe('媒体库')
    expect(noPoster.container.querySelector('.work-hero-poster')).toBeNull()
    await noPoster.unmount()
  })
})
