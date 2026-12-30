// @vitest-environment jsdom
import { act } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { DirListing, PickDirResult, TorrentConfigData, TorrentSettings } from '../../lib/endpoints'
import { ApiError } from '../../lib/api'
import { getByRole, queryByRole } from '../../test/queries'
import { mount } from '../../test/harness'

const endpoints = vi.hoisted(() => ({
  updateTorrentConfig: vi.fn(),
  clearTorrentCache: vi.fn(),
  browseDirs: vi.fn(),
  pickDir: vi.fn(),
}))
vi.mock('../../lib/endpoints', () => endpoints)

import { ENGINE_DOWN_HINT, PEER_FILTER_URL_HINT, PORT_HINT, TorrentCard } from './TorrentCard'

const SETTINGS: TorrentSettings = {
  enabled: true,
  seeding: false,
  seedAfterDownload: true,
  trackers: [],
  useDefaultTrackers: true,
  defaultTrackers: ['udp://tracker.opentrackr.org:1337/announce', 'udp://open.stealth.si:80/announce'],
  autoUpdateTrackers: true,
  peerFilterRuleUrl: '',
  portForwarding: true,
  listenPort: 6881,
  cacheDir: '/Users/you/Library/Application Support/nagare/cache/torrent',
  cacheBytes: 5_505_024, // 5.25 MB
  downloadDir: '/Users/you/Downloads/nagare',
  downloadDirIsDefault: true,
  restartRequired: false,
  engine: 'anacrolix',
  engineFallbackReason: '',
  diagnostics: {
    ipv6Available: true,
    proxyDetected: false,
    proxyBypassHint: '',
  },
}

function configResult(overrides: Partial<TorrentConfigData> = {}): TorrentConfigData {
  return { ...SETTINGS, restartRequired: false, ...overrides }
}

const mounted: Array<() => Promise<void>> = []

async function mountCard(torrent: TorrentSettings = SETTINGS) {
  const onReload = vi.fn<() => Promise<void>>().mockResolvedValue(undefined)
  const result = await mount(<TorrentCard torrent={torrent} onReload={onReload} />)
  mounted.push(result.unmount)
  return { ...result, onReload }
}

function button(container: HTMLElement, text: string): HTMLButtonElement {
  const found = Array.from(container.querySelectorAll('button')).find((b) => b.textContent === text)
  if (found === undefined) throw new Error(`找不到按钮「${text}」`)
  return found
}

/** 开关的名字就是它旁边看得见的那行字（「自动端口映射（UPnP / NAT-PMP）」），按开头认 */
function toggle(container: HTMLElement, name: string): HTMLButtonElement {
  return getByRole(container, 'switch', { name: new RegExp(`^${name}`) }) as HTMLButtonElement
}

function field<T extends HTMLInputElement | HTMLTextAreaElement>(
  container: HTMLElement,
  id: string,
): T {
  const found = container.querySelector<T>(`#${id}`)
  if (found === null) throw new Error(`找不到输入框「${id}」`)
  return found
}

/** 受控输入：走原生 setter + input 事件，React 才收得到 */
async function type(element: HTMLInputElement | HTMLTextAreaElement, value: string): Promise<void> {
  const proto =
    element instanceof HTMLTextAreaElement
      ? HTMLTextAreaElement.prototype
      : HTMLInputElement.prototype
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set
  await act(async () => {
    setter?.call(element, value)
    element.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

async function submit(container: HTMLElement): Promise<void> {
  await act(async () => {
    button(container, '保存').click()
  })
}

/** aria-describedby 指向的说明文字：开关旁那段说明读屏会跟着开关一起念 */
function description(element: HTMLElement): string {
  const ids = element.getAttribute('aria-describedby')?.split(/\s+/) ?? []
  return ids.map((id) => element.ownerDocument.getElementById(id)?.textContent ?? '').join(' ')
}

/** 「重启后生效」的提示 */
const restartNotice = (container: HTMLElement) => queryByRole(container, 'alert', { name: /重启 tomoru 后生效/ })

const status = (container: HTMLElement): string =>
  container.querySelector('.result[role="status"]')?.textContent ?? ''

beforeEach(() => {
  endpoints.updateTorrentConfig.mockResolvedValue(configResult())
  endpoints.clearTorrentCache.mockResolvedValue({ cacheBytes: 0 })
  endpoints.browseDirs.mockResolvedValue({ path: '', parent: '', dirs: [], truncated: false } satisfies DirListing)
  endpoints.pickDir.mockResolvedValue({ supported: false, cancelled: false } satisfies PickDirResult)
})

afterEach(async () => {
  while (mounted.length > 0) await mounted.pop()?.()
  vi.resetAllMocks()
  vi.restoreAllMocks()
})

describe('TorrentCard · 受控行为', () => {
  it('开关与输入按后端当前值初始化，没改动时不提示「未保存」', async () => {
    const { container } = await mountCard()
    expect(toggle(container, '下载完成后持续做种').getAttribute('aria-checked')).toBe('true')
    expect(toggle(container, '自动端口映射').getAttribute('aria-checked')).toBe('true')
    expect(field<HTMLInputElement>(container, 'torrent-listen-port').value).toBe('6881')
    expect(field<HTMLTextAreaElement>(container, 'torrent-trackers').value).toBe('')
    expect(container.querySelector('.torrent-dirty')).toBeNull()
  })

  it('拨动开关立即反映在 aria-checked 上，并提示「有未保存的改动」', async () => {
    const { container } = await mountCard()
    await act(async () => {
      toggle(container, '下载完成后持续做种').click()
    })
    expect(toggle(container, '下载完成后持续做种').getAttribute('aria-checked')).toBe('false')
    expect(container.querySelector('.torrent-dirty')?.textContent).toBe('有未保存的改动')
  })

  it('说明写清楚同盘硬链接零额外空间、关闭后立即停止做种且不影响库文件', async () => {
    const { container } = await mountCard()
    const note = description(getByRole(container, 'switch', { name: '下载完成后持续做种' }))
    expect(note).toContain('硬链接')
    expect(note).toContain('不额外占用空间')
    expect(note).toContain('立即停止所有正在做种的任务')
    expect(note).toContain('不影响已入库文件')
    expect(note).toContain('默认开启')
  })

  it('tracker 说明写明留空即只用 DHT/PEX，且只补给公开种子', async () => {
    const { container } = await mountCard()
    const note = container.querySelector('#torrent-trackers-note')?.textContent ?? ''
    expect(note).toContain('DHT / PEX')
    expect(note).toContain('公开种子')
  })

  it('内置 tracker 默认开启并列出内容；关掉后列表隐藏、保存时一并发出', async () => {
    const { container } = await mountCard()
    expect(toggle(container, '使用内置公共 tracker').getAttribute('aria-checked')).toBe('true')
    expect(container.querySelector('.torrent-default-trackers')?.textContent).toContain('udp://tracker.opentrackr.org:1337/announce')
    await act(async () => {
      toggle(container, '使用内置公共 tracker').click()
    })
    expect(container.querySelector('.torrent-default-trackers')).toBeNull()
    await submit(container)
    expect(endpoints.updateTorrentConfig).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ useDefaultTrackers: false }),
    )
  })

  it('保存把八项一起发出去；tracker 按行拆分并丢掉空行；下载目录留空表示用默认目录', async () => {
    const { container, onReload } = await mountCard()
    await act(async () => {
      toggle(container, '下载完成后持续做种').click()
    })
    await type(field(container, 'torrent-trackers'), 'udp://a.invalid:80\n\n  udp://b.invalid:80  \n')
    await submit(container)

    expect(endpoints.updateTorrentConfig).toHaveBeenCalledExactlyOnceWith({
      seedAfterDownload: false,
      portForwarding: true,
      listenPort: 6881,
      trackers: ['udp://a.invalid:80', 'udp://b.invalid:80'],
      useDefaultTrackers: true,
      autoUpdateTrackers: true,
      peerFilterRuleUrl: '',
      downloadDir: '',
    })
    expect(onReload).toHaveBeenCalledTimes(1)
    expect(status(container)).toBe('已保存')
  })

  it('自动更新公共 tracker 与 Peer 过滤规则地址可编辑、校验与保存', async () => {
    endpoints.updateTorrentConfig.mockResolvedValue(
      configResult({ autoUpdateTrackers: false, peerFilterRuleUrl: 'https://example.com/peers.txt' }),
    )
    const { container } = await mountCard()
    expect(toggle(container, '自动更新公共 tracker').getAttribute('aria-checked')).toBe('true')

    await act(async () => {
      toggle(container, '自动更新公共 tracker').click()
    })
    await type(field(container, 'torrent-peer-filter-rule-url'), '  https://example.com/peers.txt  ')
    expect(container.querySelector('.torrent-dirty')?.textContent).toBe('有未保存的改动')

    await submit(container)
    expect(endpoints.updateTorrentConfig).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        autoUpdateTrackers: false,
        peerFilterRuleUrl: 'https://example.com/peers.txt',
      }),
    )
    expect(field<HTMLInputElement>(container, 'torrent-peer-filter-rule-url').value).toBe('https://example.com/peers.txt')
    expect(container.querySelector('.torrent-dirty')).toBeNull()
  })

  it.each<[string]>([
    ['http://example.com/peers.txt'],
    ['file:///etc/passwd'],
    ['javascript:alert(1)'],
    ['https://'],
    ['https:///missing-host'],
    ['https://user:pass@example.com/peers.txt'],
    ['https://user@example.com/peers.txt'],
    ['https://@example.com/peers.txt'],
    ['not-a-url'],
    [`https://example.com/${'a'.repeat(2040)}`],
  ])('非法 Peer 过滤规则地址 %j 不发请求，给出中文说明', async (rawUrl) => {
    const { container } = await mountCard()
    await type(field(container, 'torrent-peer-filter-rule-url'), rawUrl)
    await submit(container)
    expect(endpoints.updateTorrentConfig).not.toHaveBeenCalled()
    expect(container.querySelector('.result--err[role="status"]')?.textContent).toBe(PEER_FILTER_URL_HINT)
  })

  it('保存后以后端返回值回填，「未保存」提示消失', async () => {
    endpoints.updateTorrentConfig.mockResolvedValue(
      configResult({ seedAfterDownload: false, listenPort: 51413, trackers: ['udp://a.invalid:80'] }),
    )
    const { container } = await mountCard()
    await act(async () => {
      toggle(container, '下载完成后持续做种').click()
    })
    await submit(container)

    expect(toggle(container, '下载完成后持续做种').getAttribute('aria-checked')).toBe('false')
    expect(field<HTMLInputElement>(container, 'torrent-listen-port').value).toBe('51413')
    expect(field<HTMLTextAreaElement>(container, 'torrent-trackers').value).toBe('udp://a.invalid:80')
    expect(container.querySelector('.torrent-dirty')).toBeNull()
  })

  it('保存失败：显示后端中文错误，不刷新设置', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    endpoints.updateTorrentConfig.mockRejectedValue(new Error('监听端口已被占用'))
    const { container, onReload } = await mountCard()
    await submit(container)
    expect(container.querySelector('.result--err[role="status"]')?.textContent).toBe('监听端口已被占用')
    expect(onReload).not.toHaveBeenCalled()
  })
})

describe('TorrentCard · 端口校验', () => {
  it.each<[string]>([['65536'], ['-1'], ['abc'], [''], ['80.5']])(
    '非法端口 %j 不发请求，给出中文说明',
    async (value) => {
      const { container } = await mountCard()
      await type(field(container, 'torrent-listen-port'), value)
      await submit(container)
      expect(endpoints.updateTorrentConfig).not.toHaveBeenCalled()
      expect(container.querySelector('.result--err[role="status"]')?.textContent).toBe(PORT_HINT)
    },
  )

  it.each<[string, number]>([
    ['0', 0],
    ['1', 1],
    ['65535', 65535],
    [' 51413 ', 51413],
  ])('合法端口 %j → %s', async (value, expected) => {
    const { container } = await mountCard()
    await type(field(container, 'torrent-listen-port'), value)
    await submit(container)
    expect(endpoints.updateTorrentConfig).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ listenPort: expected }),
    )
  })
})

describe('TorrentCard · 下载目录', () => {
  it('默认目录做占位；填了就随保存发出去，回填后端规范过的路径', async () => {
    endpoints.updateTorrentConfig.mockResolvedValue(configResult({ downloadDir: '/Volumes/Anime', downloadDirIsDefault: false }))
    const { container } = await mountCard()
    const input = field<HTMLInputElement>(container, 'torrent-download-dir')
    expect(input.value).toBe('')
    expect(input.placeholder).toBe('/Users/you/Downloads/nagare')
    await type(input, '  /Volumes/Anime/  ')
    expect(container.textContent).toContain('有未保存的改动')
    await submit(container)
    expect(endpoints.updateTorrentConfig).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ downloadDir: '/Volumes/Anime/' }))
    expect(input.value).toBe('/Volumes/Anime')
    expect(container.textContent).not.toContain('有未保存的改动')
  })

  it('系统原生选择器可用时：选定目录直接回填并标脏；取消时保持不变', async () => {
    endpoints.pickDir
      .mockResolvedValueOnce({ supported: true, cancelled: false, path: '/Volumes/SSD/Anime' } satisfies PickDirResult)
      .mockResolvedValueOnce({ supported: true, cancelled: true } satisfies PickDirResult)

    const { container } = await mountCard()
    const browse = button(container, '浏览…')
    const input = field<HTMLInputElement>(container, 'torrent-download-dir')

    await act(async () => {
      browse.click()
    })
    expect(endpoints.pickDir).toHaveBeenNthCalledWith(1, {
      initialDir: SETTINGS.downloadDir,
      prompt: '选择下载目录',
    })
    expect(input.value).toBe('/Volumes/SSD/Anime')
    expect(container.textContent).toContain('有未保存的改动')
    expect(container.querySelector('.folder-browser')).toBeNull()

    await act(async () => {
      browse.click()
    })
    expect(endpoints.pickDir).toHaveBeenNthCalledWith(2, {
      initialDir: '/Volumes/SSD/Anime',
      prompt: '选择下载目录',
    })
    expect(input.value).toBe('/Volumes/SSD/Anime')
    expect(container.querySelector('.folder-browser')).toBeNull()
  })

  it('原生选择器返回 409 时展示中文错误且不打开内嵌浏览；其他错误回退到内嵌浏览', async () => {
    endpoints.pickDir
      .mockRejectedValueOnce(new ApiError('文件夹选择窗口已打开，请先完成或取消当前选择', 409))
      .mockRejectedValueOnce(new ApiError('接口不可用', 404))

    const { container } = await mountCard()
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

  it('原生选择器打开期间连点「浏览…」不会重复发起请求', async () => {
    let finish: (res: PickDirResult) => void = () => {}
    endpoints.pickDir.mockImplementation(
      () => new Promise<PickDirResult>((resolve) => { finish = resolve }),
    )

    const { container } = await mountCard()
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

  it('点「浏览…」在原生选择器不支持时回退到逐层点选下载目录，选定后回填输入框、收起面板并还原焦点', async () => {
    endpoints.browseDirs
      .mockResolvedValueOnce({
        path: '',
        parent: '',
        dirs: [{ name: '下载', path: '/Users/you/Downloads' }],
        truncated: false,
      } satisfies DirListing)
      .mockResolvedValueOnce({
        path: '/Users/you/Downloads',
        parent: '/Users/you',
        dirs: [{ name: 'Anime', path: '/Users/you/Downloads/Anime' }],
        truncated: false,
      } satisfies DirListing)
      .mockResolvedValueOnce({
        path: '/Users/you/Downloads/Anime',
        parent: '/Users/you/Downloads',
        dirs: [],
        truncated: false,
      } satisfies DirListing)
    endpoints.updateTorrentConfig.mockResolvedValue(
      configResult({ downloadDir: '/Users/you/Downloads/Anime', downloadDirIsDefault: false }),
    )

    const { container } = await mountCard()
    const browse = button(container, '浏览…')
    expect(browse.getAttribute('aria-expanded')).toBe('false')

    await act(async () => {
      browse.click()
    })
    expect(browse.getAttribute('aria-expanded')).toBe('true')
    expect(container.querySelector('.folder-browser')).not.toBeNull()
    expect(container.textContent).toContain('先点进要保存下载文件的文件夹')

    const enter = (name: string) => {
      const item = Array.from(container.querySelectorAll<HTMLButtonElement>('.folder-browser-item')).find((b) =>
        b.textContent?.includes(name),
      )
      if (item === undefined) throw new Error(`找不到文件夹「${name}」`)
      return item
    }

    await act(async () => {
      enter('下载').click()
    })
    await act(async () => {
      enter('Anime').click()
    })
    await act(async () => {
      button(container, '选择这个文件夹').click()
    })

    expect(container.querySelector('.folder-browser')).toBeNull()
    expect(browse.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(browse)
    expect(field<HTMLInputElement>(container, 'torrent-download-dir').value).toBe('/Users/you/Downloads/Anime')
    expect(container.textContent).toContain('有未保存的改动')

    await submit(container)
    expect(endpoints.updateTorrentConfig).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({ downloadDir: '/Users/you/Downloads/Anime' }),
    )
  })

  it('在目录浏览器里点「取消」或按 Esc 只收起面板并还原焦点，不改动下载目录', async () => {
    endpoints.browseDirs.mockResolvedValue({
      path: '',
      parent: '',
      dirs: [{ name: '下载', path: '/Users/you/Downloads' }],
      truncated: false,
    } satisfies DirListing)

    const { container } = await mountCard({
      ...SETTINGS,
      downloadDir: '/Volumes/Media',
      downloadDirIsDefault: false,
    })
    const browse = button(container, '浏览…')

    await act(async () => {
      browse.click()
    })
    await act(async () => {
      button(container, '取消').click()
    })
    expect(container.querySelector('.folder-browser')).toBeNull()
    expect(document.activeElement).toBe(browse)
    expect(field<HTMLInputElement>(container, 'torrent-download-dir').value).toBe('/Volumes/Media')

    await act(async () => {
      browse.click()
    })
    const panel = container.querySelector<HTMLElement>('.folder-browser')!
    await act(async () => {
      panel.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))
    })
    expect(container.querySelector('.folder-browser')).toBeNull()
    expect(document.activeElement).toBe(browse)
    expect(field<HTMLInputElement>(container, 'torrent-download-dir').value).toBe('/Volumes/Media')
  })
})

describe('TorrentCard · 重启提示', () => {
  it('restartRequired=true 时提示重启后生效', async () => {
    endpoints.updateTorrentConfig.mockResolvedValue(
      configResult({ listenPort: 51413, restartRequired: true }),
    )
    const { container } = await mountCard()
    await type(field(container, 'torrent-listen-port'), '51413')
    await submit(container)
    expect(restartNotice(container)).not.toBeNull()
  })

  it('设置载荷里 restartRequired=true（改过端口还没重启就刷新了页面）时，一打开就提示', async () => {
    const { container } = await mountCard({ ...SETTINGS, restartRequired: true })
    expect(restartNotice(container)).not.toBeNull()
  })

  it('restartRequired=false 时不出重启提示', async () => {
    const { container } = await mountCard()
    await submit(container)
    expect(restartNotice(container)).toBeNull()
  })
})

describe('TorrentCard · 缓存', () => {
  it('显示缓存占用与目录，并说明当前清理策略', async () => {
    const { container } = await mountCard()
    const text = container.textContent ?? ''
    expect(text).toContain('5.25 MB')
    expect(text).toContain(SETTINGS.cacheDir)
    expect(text).toContain('停止播放即删除该种子的分片，启动与退出时各清空一次')
  })

  it('「清空缓存」调接口、按返回值更新占用并刷新设置', async () => {
    const { container, onReload } = await mountCard()
    await act(async () => {
      button(container, '清空缓存').click()
    })
    expect(endpoints.clearTorrentCache).toHaveBeenCalledTimes(1)
    expect(onReload).toHaveBeenCalledTimes(1)
    expect(status(container)).toBe('已清空缓存 · 当前占用 0 B')
    expect(container.querySelector('.kv-list dd')?.textContent).toBe('0 B')
  })

  it('清空失败：显示中文错误', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    endpoints.clearTorrentCache.mockRejectedValue(new Error('缓存目录里有文件被占用，删不掉'))
    const { container } = await mountCard()
    await act(async () => {
      button(container, '清空缓存').click()
    })
    expect(container.querySelector('.result--err[role="status"]')?.textContent).toBe(
      '缓存目录里有文件被占用，删不掉',
    )
  })
})

describe('TorrentCard · 引擎不可用', () => {
  it('顶部给出明确提示，所有开关与按钮禁用（不能只是点了没反应）', async () => {
    const { container } = await mountCard({ ...SETTINGS, enabled: false })
    expect(container.querySelector('.alert-warn[role="alert"]')?.textContent).toBe(ENGINE_DOWN_HINT)

    expect(toggle(container, '下载完成后持续做种').disabled).toBe(true)
    expect(toggle(container, '自动端口映射').disabled).toBe(true)
    expect(toggle(container, '自动更新公共 tracker').disabled).toBe(true)
    expect(field<HTMLInputElement>(container, 'torrent-listen-port').disabled).toBe(true)
    expect(field<HTMLTextAreaElement>(container, 'torrent-trackers').disabled).toBe(true)
    expect(field<HTMLInputElement>(container, 'torrent-peer-filter-rule-url').disabled).toBe(true)
    expect(field<HTMLInputElement>(container, 'torrent-download-dir').disabled).toBe(true)
    expect(button(container, '浏览…').disabled).toBe(true)
    expect(button(container, '保存').disabled).toBe(true)
    expect(button(container, '清空缓存').disabled).toBe(true)
  })

  it('引擎正常时不出这条提示', async () => {
    const { container } = await mountCard()
    expect(container.querySelector('.alert-warn')).toBeNull()
  })
})

describe('TorrentCard · 引擎状态与网络诊断', () => {
  it('展示当前磁力引擎与 IPv6 状态', async () => {
    const { container } = await mountCard({
      ...SETTINGS,
      engine: 'rqbit',
      diagnostics: { ipv6Available: true, proxyDetected: false, proxyBypassHint: '' },
    })
    expect(container.textContent).toContain('当前磁力引擎：rqbit')
    expect(container.textContent).toContain('IPv6：可用')
  })

  it('展示引擎回退原因与代理绕过提示', async () => {
    const { container } = await mountCard({
      ...SETTINGS,
      engine: 'anacrolix',
      engineFallbackReason: 'rqbit 绑定端口失败',
      diagnostics: {
        ipv6Available: false,
        proxyDetected: true,
        proxyBypassHint: '检测到本地代理环境变量，请绕过 BT 流量。',
      },
    })
    expect(container.textContent).toContain('IPv6：不可用（仅 IPv4）')
    expect(container.textContent).toContain('磁力引擎已回退到 anacrolix：rqbit 绑定端口失败')
    expect(container.textContent).toContain('检测到本地代理环境变量，请绕过 BT 流量。')
  })
})
