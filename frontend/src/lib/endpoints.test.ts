// @vitest-environment jsdom
// M2/M4 契约层：只验「路径 + 编码 + 方法 + body」，信封解析归 api.ts 的测试管。
// apiFetch 会读 sessionStorage 里的 token，所以需要 jsdom。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  applyUpdate,
  checkUpdate,
  fetchSources,
  fetchUpdate,
  redetectMpv,
  reloadSources,
  searchMagnets,
  selfCheckSource,
  setSourceEnabled,
  setUpdateEnabled,
  shutdownNagare,
  stopDownloadSeeding,
  streamPluginMagnets,
  streamSourceCandidates,
  syncSources,
  updateSourcePluginConfig,
  updateRulesConfig,
} from './endpoints'
import { fetchEpisodeOffset, usableOffset } from './episodeOffset'
import { TOKEN_STORAGE_KEY } from './token'
import { installLocalStorage } from '../test/storage'

interface Captured {
  url: string
  method: string
  body: unknown
}

/** 把 fetch 桩成「记录请求、回一个空 data 信封」 */
function stubFetch(data: unknown = {}): { calls: Captured[] } {
  const calls: Captured[] = []
  const impl = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
    const rawBody = init?.body
    calls.push({
      url,
      method: init?.method ?? 'GET',
      body: typeof rawBody === 'string' ? (JSON.parse(rawBody) as unknown) : undefined,
    })
    return new Response(JSON.stringify({ success: true, data }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }
  vi.stubGlobal('fetch', vi.fn(impl))
  return { calls }
}

beforeEach(() => {
  installLocalStorage()
  window.sessionStorage.setItem(TOKEN_STORAGE_KEY, '9f86d081884c7d659a2feaa0c55ad015')
})

afterEach(() => {
  vi.unstubAllGlobals()
  window.sessionStorage.clear()
})

describe('searchMagnets', () => {
  it('q 走 encodeURIComponent：中文与 & 都不能裸露在 query 里', async () => {
    const { calls } = stubFetch({ query: '', items: [], sources: [] })
    const query = '葬送的芙莉莲 & 1080p #2'
    await searchMagnets(query)

    expect(calls).toHaveLength(1)
    const { url, method } = calls[0]
    expect(method).toBe('GET')
    expect(url).toBe(`/api/search?q=${encodeURIComponent(query)}`)
    // 编码后只有一个 query 参数，& 与 # 没有把它切开
    expect(url.split('?')[1]).not.toContain('&')
    expect(url).not.toContain('#')
    // 反解回来与原文一致
    expect(new URL(url, 'http://127.0.0.1').searchParams.get('q')).toBe(query)
  })

  it('返回信封里的 data', async () => {
    const result = { query: 'x', items: [], sources: [] }
    stubFetch(result)
    await expect(searchMagnets('x')).resolves.toEqual(result)
  })

  it('作品上下文：连续编号只在与集号不同时才带，别名逐个编码', async () => {
    const { calls } = stubFetch({ query: '', items: [], sources: [] })
    await searchMagnets('某作品', { episode: 3, absolute: 15, anilistId: 7, year: 2026, altTitles: ['A&B'] })
    await searchMagnets('某作品', { episode: 3, absolute: 3 })
    const first = new URL(calls[0]!.url, 'http://127.0.0.1').searchParams
    expect([first.get('episode'), first.get('absolute'), first.get('anilist'), first.get('year'), first.getAll('title')]).toEqual(['3', '15', '7', '2026', ['A&B']])
    expect(new URL(calls[1]!.url, 'http://127.0.0.1').searchParams.has('absolute')).toBe(false)
  })
})

describe('fetchEpisodeOffset', () => {
  it('known=false 一律当未知（偏移字段归零），已知的原样给出', async () => {
    const { calls } = stubFetch({ known: true, offset: 12 })
    await expect(fetchEpisodeOffset(182255)).resolves.toEqual({ known: true, offset: 12 })
    expect(calls[0]).toMatchObject({ url: '/api/anime/182255/episode-offset', method: 'GET' })
    stubFetch({ known: false, offset: 9 })
    await expect(fetchEpisodeOffset(1)).resolves.toEqual({ known: false, offset: 0 })
    stubFetch({ known: true, offset: -3 })
    await expect(fetchEpisodeOffset(1)).resolves.toEqual({ known: false, offset: 0 })
    stubFetch({ known: true, offset: 60, ruleOffsets: [12, 0, 12, -1] })
    await expect(fetchEpisodeOffset(179062)).resolves.toEqual({ known: true, offset: 60, ruleOffsets: [12, -1] })
    stubFetch({ known: false, offset: 0, ruleOffsets: [12] })
    await expect(fetchEpisodeOffset(179062)).resolves.toEqual({ known: false, offset: 0, ruleOffsets: [12] })
    stubFetch({ offset: 12 })
    await expect(fetchEpisodeOffset(1)).rejects.toThrow('格式无效')
  })

  it('usableOffset 只认已知且大于 0 的偏移', () => {
    expect(usableOffset({ known: true, offset: 12 })).toBe(12)
    expect(usableOffset({ known: true, offset: 0 })).toBeUndefined()
    expect(usableOffset({ known: false, offset: 12 })).toBeUndefined()
    expect(usableOffset(null)).toBeUndefined()
  })
})

describe('sources 端点', () => {
  it('fetchSources → GET /api/sources', async () => {
    const { calls } = stubFetch({ sources: [], rules: {} })
    await fetchSources()
    expect(calls[0]).toMatchObject({ url: '/api/sources', method: 'GET' })
  })

  it('setSourceEnabled：id 进路径要编码，body 只带 enabled', async () => {
    const { calls } = stubFetch()
    await setSourceEnabled('a/b c', false)
    expect(calls[0]).toEqual({
      url: '/api/sources/a%2Fb%20c/enabled',
      method: 'POST',
      body: { enabled: false },
    })
  })

  it('selfCheckSource → POST /api/sources/{id}/selfcheck，无 body', async () => {
    const outcome = { source: 'x', state: 'ok', count: 1, rawCount: 1, dropped: 0, latencyMs: 5 }
    const { calls } = stubFetch(outcome)
    await expect(selfCheckSource('x')).resolves.toEqual(outcome)
    expect(calls[0]).toEqual({ url: '/api/sources/x/selfcheck', method: 'POST', body: undefined })
  })

  it('reloadSources / syncSources → POST 固定路径', async () => {
    const { calls } = stubFetch({ loaded: 0, errors: [] })
    await reloadSources()
    await syncSources()
    expect(calls.map((call) => [call.url, call.method])).toEqual([
      ['/api/sources/reload', 'POST'],
      ['/api/sources/sync', 'POST'],
    ])
  })

  it('updateRulesConfig：body 只带传入的字段', async () => {
    const { calls } = stubFetch({ remoteUrl: 'https://example.invalid/rules' })
    await updateRulesConfig({ remoteUrl: 'https://example.invalid/rules' })
    expect(calls[0]).toEqual({
      url: '/api/sources/config',
      method: 'POST',
      body: { remoteUrl: 'https://example.invalid/rules' },
    })
  })
})

describe('本地来源插件端点', () => {
  it('保存配置发送显式开关和两个绝对路径', async () => {
    const view = { config: { enabled: true, executable: '/opt/nagare-source', root: '/srv/sources' }, status: { phase: 'ready' }, sources: [] }
    const { calls } = stubFetch(view)
    await expect(updateSourcePluginConfig(view.config)).resolves.toEqual(view)
    expect(calls[0]).toEqual({
      url: '/api/source-plugin/config', method: 'POST', body: view.config,
    })
  })

  it('候选流按到达顺序逐条交给界面，并要求 done 收尾', async () => {
    const candidate = {
      schema: 'nagare-candidate/v1' as const,
      id: 'first', sourceId: 'web-a', tier: 1, matchConfidence: 0.98,
      match: { basis: ['title', 'episode'] },
      transport: { type: 'hls' as const, url: 'https://secret.invalid/play.m3u8' },
      metadata: { resolution: '1080p' },
    }
    const encoder = new TextEncoder()
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(encoder.encode(`${JSON.stringify({ event: 'candidate', candidate })}\n{"event":"done",`))
        controller.enqueue(encoder.encode('"queried":1,"succeeded":1,"failed":0,"durationMs":8}\n'))
        controller.close()
      },
    })
    vi.stubGlobal('fetch', vi.fn(async () => new Response(stream, { status: 200, headers: { 'Content-Type': 'application/x-ndjson; charset=utf-8' } })))
    const events: string[] = []
    await streamSourceCandidates({
      schema: 'nagare-resolve-request/v1', subject: { ids: { anilist: '7' }, titles: ['测试'] }, episode: { number: '2' },
    }, event => events.push(event.event))
    expect(events).toEqual(['candidate', 'done'])
  })

  it('候选流没有 done 时明确报错', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(
      '{"event":"source_error","sourceId":"a","category":"network","message":"timeout","retryable":true}\n',
      { status: 200, headers: { 'Content-Type': 'application/x-ndjson' } },
    )))
    await expect(streamSourceCandidates({
      schema: 'nagare-resolve-request/v1', subject: { ids: { anilist: '7' }, titles: ['测试'] }, episode: { number: '2' },
    }, () => {})).rejects.toThrow('候选流未正常完成')
  })

  it('streamPluginMagnets 在正数 bgmId 时带上 bgm 查询参数，0 或缺省时不带', async () => {
    const urls: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
      urls.push(String(input))
      return new Response('{"event":"done"}\n', { status: 200, headers: { 'Content-Type': 'application/x-ndjson' } })
    }))
    await streamPluginMagnets('冰之城墙', { episode: 1, anilistId: 213805, bgmId: 665390 }, () => {})
    await streamPluginMagnets('冰之城墙', { episode: 1, anilistId: 213805, bgmId: 0 }, () => {})
    await streamPluginMagnets('冰之城墙', { episode: 1, anilistId: 213805 }, () => {})
    expect(urls[0]).toContain('anilist=213805&bgm=665390')
    expect(urls[1]).not.toContain('bgm=')
    expect(urls[2]).not.toContain('bgm=')
  })
})

describe('M4 运行时端点', () => {
  it('redetectMpv → POST /api/mpv/detect，无 body，返回 MpvInfo', async () => {
    const info = { found: true, path: '/opt/homebrew/bin/mpv', version: '0.38.0', source: 'path' }
    const { calls } = stubFetch(info)
    await expect(redetectMpv()).resolves.toEqual(info)
    expect(calls[0]).toEqual({ url: '/api/mpv/detect', method: 'POST', body: undefined })
  })

  it('fetchUpdate → GET /api/update；checkUpdate → POST /api/update/check', async () => {
    const view = {
      enabled: true,
      current: '0.1.0',
      latest: '',
      available: false,
      url: '',
      checkedAt: null,
      error: '',
    }
    const { calls } = stubFetch(view)
    await expect(fetchUpdate()).resolves.toEqual(view)
    await expect(checkUpdate()).resolves.toEqual(view)
    expect(calls.map((call) => [call.url, call.method, call.body])).toEqual([
      ['/api/update', 'GET', undefined],
      ['/api/update/check', 'POST', undefined],
    ])
  })

  it('setUpdateEnabled → POST /api/update/config，body 只带 enabled', async () => {
    const { calls } = stubFetch({ enabled: false })
    await setUpdateEnabled(false)
    expect(calls[0]).toEqual({
      url: '/api/update/config',
      method: 'POST',
      body: { enabled: false },
    })
  })

  it('applyUpdate → POST /api/update/apply，无 body，返回新版本号', async () => {
    const { calls } = stubFetch({ version: '0.2.0' })
    await expect(applyUpdate()).resolves.toEqual({ version: '0.2.0' })
    expect(calls[0]).toEqual({ url: '/api/update/apply', method: 'POST', body: undefined })
  })

  it('shutdownNagare → POST /api/shutdown，空 data 也算成功', async () => {
    const { calls } = stubFetch({})
    await expect(shutdownNagare()).resolves.toBeUndefined()
    expect(calls[0]).toEqual({ url: '/api/shutdown', method: 'POST', body: undefined })
  })

  it('stopDownloadSeeding → POST /api/downloads/{id}/stop-seeding，id 编码并返回 download', async () => {
    const download = { id: 'abc', state: 'done', seeding: false, uploadedBytes: 1024 }
    const { calls } = stubFetch({ download })
    await expect(stopDownloadSeeding(' a/b c ')).resolves.toEqual(download)
    expect(calls[0]).toEqual({
      url: '/api/downloads/a%2Fb%20c/stop-seeding',
      method: 'POST',
      body: undefined,
    })
    expect(() => stopDownloadSeeding('')).toThrow('无效的下载任务 ID')
    expect(() => stopDownloadSeeding('..')).toThrow('无效的下载任务 ID')
  })
})
