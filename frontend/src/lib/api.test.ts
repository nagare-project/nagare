import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiFetch, isAbortError } from './api'

vi.mock('./token', () => ({ acquireToken: () => 'test-token' }))

describe('apiFetch abort handling', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('主动中止请求保留 AbortError，不误报成后端未启动', async () => {
    const controller = new AbortController()
    vi.stubGlobal('fetch', vi.fn((_input: RequestInfo | URL, init?: RequestInit) => new Promise((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new DOMException('The operation was aborted.', 'AbortError')))
    })))

    const pending = apiFetch('/api/library/association', { method: 'PUT', signal: controller.signal })
    controller.abort()

    let caught: unknown
    try {
      await pending
    } catch (err) {
      caught = err
    }
    expect(isAbortError(caught)).toBe(true)
    expect(caught).not.toBeInstanceOf(ApiError)
  })

  it('真正的网络失败仍包装为 ApiError', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')))

    await expect(apiFetch('/api/health')).rejects.toThrow('无法连接到 tomoru 后端')
  })
})
