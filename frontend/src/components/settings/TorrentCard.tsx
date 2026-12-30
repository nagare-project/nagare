import { useEffect, useId, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import { ApiError } from '../../lib/api'
import { inFlight } from '../../lib/busy'
import { clearTorrentCache, pickDir, updateTorrentConfig } from '../../lib/endpoints'
import type { TorrentSettings } from '../../lib/endpoints'
import { errorText, formatBytes } from '../../lib/format'
import { mono } from '../../theme'
import { FolderBrowser } from '../library/FolderBrowser'
import { Icon } from '../ui/Icon'
import '../../styles/panels.css'
import './cards.css'

/** 端口校验失败的文案（0 = 交给系统随机分配） */
export const PORT_HINT = '监听端口必须是 0–65535 的整数（0 表示由系统随机分配）'

/** Peer 过滤规则地址校验失败的文案 */
export const PEER_FILTER_URL_HINT =
  'Peer 过滤规则地址必须留空或填写有效的 https:// 网址（不超过 2048 个字符）'

const MAX_PEER_FILTER_URL_LEN = 2048

/** 引擎起不来时的提示：降级运行可以，但不能只是按钮点了没反应 */
export const ENGINE_DOWN_HINT =
  '磁力引擎启动失败，边下边播不可用。请查看日志（「关于 tomoru」里有日志路径），确认缓存目录可写、监听端口没被占用。'

type Action = 'save' | 'clear'

/** 动作结果行状态机 */
type ActionState =
  | { phase: 'idle' }
  | { phase: 'busy'; action: Action }
  | { phase: 'ok'; text: string }
  | { phase: 'error'; message: string }

export interface TorrentCardProps {
  torrent: TorrentSettings
  /** 保存 / 清缓存成功后刷新设置，让别处（搜索页的播放按钮）跟着变 */
  onReload: () => Promise<void>
}

/**
 * 设置页「磁力」卡：下载完成后持续做种 · 自动端口映射 · 监听端口 · tracker 列表 · 下载目录 · 缓存占用。
 *
 * 四项配置一起保存（一次 POST /api/torrent/config）：端口类改动后端会回
 * restartRequired，界面据此提示重启。表单脏了会显式提示「有未保存的改动」，
 * 免得开关拨完以为已经生效。
 */
export function TorrentCard({ torrent, onReload }: TorrentCardProps) {
  // saved = 后端已生效的值，用来判断表单是否脏
  const [saved, setSaved] = useState<TorrentSettings>(torrent)
  const [seedAfterDownload, setSeedAfterDownload] = useState(torrent.seedAfterDownload)
  const [portForwarding, setPortForwarding] = useState(torrent.portForwarding)
  const [listenPort, setListenPort] = useState(String(torrent.listenPort))
  const [trackersText, setTrackersText] = useState(torrent.trackers.join('\n'))
  const [useDefaultTrackers, setUseDefaultTrackers] = useState(torrent.useDefaultTrackers)
  const [autoUpdateTrackers, setAutoUpdateTrackers] = useState(torrent.autoUpdateTrackers)
  const [peerFilterRuleUrl, setPeerFilterRuleUrl] = useState(torrent.peerFilterRuleUrl)
  // 留空 = 用默认目录（后端给的 downloadDir 就是默认目录本身，用来当占位提示）
  const [downloadDir, setDownloadDir] = useState(customDownloadDir(torrent))
  // 设置载荷里就带着：改过端口还没重启时，刷新页面后提示照样在
  const [restartRequired, setRestartRequired] = useState(torrent.restartRequired)
  const [state, setState] = useState<ActionState>({ phase: 'idle' })
  const [browsingDir, setBrowsingDir] = useState(false)
  const [pickingDir, setPickingDir] = useState(false)
  const pickingRef = useRef(false)
  const mountedRef = useRef(true)
  const browseRef = useRef<HTMLButtonElement>(null)
  const returnFocus = useRef(false)
  const browsePanelId = useId()

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
    }
  }, [])

  const busy = state.phase === 'busy'
  const browseBusy = busy || pickingDir
  // 引擎没起来时整张卡不可用（disabled）；请求进行中只是暂时不响应（inFlight / 只读，焦点留在原处，见 lib/busy.ts）
  const engineDown = !torrent.enabled

  // 目录浏览面板收起后把焦点还给「浏览…」按钮，键盘用户不会被甩回页面顶部
  useEffect(() => {
    if (browsingDir || busy || !returnFocus.current) return
    returnFocus.current = false
    browseRef.current?.focus()
  }, [browsingDir, busy])

  function closeBrowser(): void {
    returnFocus.current = true
    setBrowsingDir(false)
  }

  function handleChooseDir(chosen: string): void {
    setDownloadDir(chosen)
    closeBrowser()
  }

  async function handleBrowseDir(): Promise<void> {
    if (browsingDir) {
      closeBrowser()
      return
    }
    if (pickingRef.current || busy) return
    pickingRef.current = true
    setPickingDir(true)
    try {
      const res = await pickDir({
        initialDir: downloadDir.trim() || saved.downloadDir,
        prompt: '选择下载目录',
      })
      if (!mountedRef.current) return
      if (res.supported) {
        if (!res.cancelled && res.path) {
          setDownloadDir(res.path)
        }
        return
      }
      setBrowsingDir(true)
    } catch (err) {
      if (!mountedRef.current) return
      if (err instanceof ApiError && err.status === 409) {
        setState({ phase: 'error', message: errorText(err, '文件夹选择窗口已打开，请先完成或取消当前选择') })
        return
      }
      setBrowsingDir(true)
    } finally {
      pickingRef.current = false
      if (mountedRef.current) setPickingDir(false)
    }
  }
  const trackers = parseTrackers(trackersText)
  const dirty =
    seedAfterDownload !== saved.seedAfterDownload ||
    portForwarding !== saved.portForwarding ||
    listenPort.trim() !== String(saved.listenPort) ||
    useDefaultTrackers !== saved.useDefaultTrackers ||
    autoUpdateTrackers !== saved.autoUpdateTrackers ||
    peerFilterRuleUrl.trim() !== saved.peerFilterRuleUrl ||
    trackers.join('\n') !== saved.trackers.join('\n') ||
    downloadDir.trim() !== customDownloadDir(saved)

  function handleSave(event: FormEvent<HTMLFormElement>): void {
    event.preventDefault()
    if (busy) return
    const port = parsePort(listenPort)
    if (port === null) {
      setState({ phase: 'error', message: PORT_HINT })
      return
    }
    const ruleUrl = validatePeerFilterRuleUrl(peerFilterRuleUrl)
    if (ruleUrl === null) {
      setState({ phase: 'error', message: PEER_FILTER_URL_HINT })
      return
    }
    setBrowsingDir(false)
    setState({ phase: 'busy', action: 'save' })
    void (async () => {
      try {
        const next = await updateTorrentConfig({
          seedAfterDownload,
          portForwarding,
          listenPort: port,
          trackers,
          useDefaultTrackers,
          autoUpdateTrackers,
          peerFilterRuleUrl: ruleUrl,
          downloadDir: downloadDir.trim(),
        })
        // 以后端返回值为准回填：后端可能规范化端口 / 去重 tracker
        setSaved(next)
        setSeedAfterDownload(next.seedAfterDownload)
        setPortForwarding(next.portForwarding)
        setListenPort(String(next.listenPort))
        setTrackersText(next.trackers.join('\n'))
        setUseDefaultTrackers(next.useDefaultTrackers)
        setAutoUpdateTrackers(next.autoUpdateTrackers)
        setPeerFilterRuleUrl(next.peerFilterRuleUrl)
        setDownloadDir(customDownloadDir(next))
        setRestartRequired(next.restartRequired)
        setState({ phase: 'ok', text: '已保存' })
        await onReload()
      } catch (err) {
        console.error('保存磁力设置失败', err)
        setState({ phase: 'error', message: errorText(err, '保存磁力设置失败') })
      }
    })()
  }

  function handleClearCache(): void {
    setState({ phase: 'busy', action: 'clear' })
    void (async () => {
      try {
        const result = await clearTorrentCache()
        setSaved((current) => ({ ...current, cacheBytes: result.cacheBytes }))
        setState({ phase: 'ok', text: `已清空缓存 · 当前占用 ${formatBytes(result.cacheBytes)}` })
        await onReload()
      } catch (err) {
        console.error('清空磁力缓存失败', err)
        setState({ phase: 'error', message: errorText(err, '清空磁力缓存失败') })
      }
    })()
  }

  const view = actionView(state)

  return (
    <section className="info-panel" aria-labelledby="torrent-heading">
      <h3 id="torrent-heading" className="info-panel-title">
        连接与下载
      </h3>

      {!torrent.enabled && (
        <p className="alert-warn" role="alert">
          {ENGINE_DOWN_HINT}
        </p>
      )}

      <p className="info-panel-note">
        {torrent.engine !== '' && (
          <>
            当前磁力引擎：<span style={mono}>{torrent.engine}</span>
            {' · '}
          </>
        )}
        IPv6：{torrent.diagnostics.ipv6Available ? '可用' : '不可用（仅 IPv4）'}
      </p>

      {torrent.engineFallbackReason !== '' && (
        <p className="alert-warn" role="note">
          磁力引擎已回退到 {torrent.engine || 'anacrolix'}：{torrent.engineFallbackReason}
        </p>
      )}

      {torrent.diagnostics.proxyDetected && torrent.diagnostics.proxyBypassHint !== '' && (
        <p className="alert-warn" role="note">
          {torrent.diagnostics.proxyBypassHint}
        </p>
      )}

      <form className="torrent-form" onSubmit={handleSave} noValidate>
        <label className="toggle-row">
          <span id="torrent-seed-after-download-label" className="toggle-row-label">下载完成后持续做种</span>
          <span id="torrent-seed-after-download-note" className="toggle-row-note">
            下载完成并加入媒体库后继续向其他节点分享；同磁盘下通过硬链接共享文件，不额外占用空间。关闭后会立即停止所有正在做种的任务（不影响已入库文件）。默认开启。
          </span>
          <button
            type="button"
            role="switch"
            className="switch"
            aria-checked={seedAfterDownload}
            aria-labelledby="torrent-seed-after-download-label"
            aria-describedby="torrent-seed-after-download-note"
            disabled={engineDown}
            {...inFlight(busy, () => setSeedAfterDownload(!seedAfterDownload))}
          >
            <span className="switch-knob" aria-hidden="true" />
          </button>
        </label>

        <label className="toggle-row">
          <span id="torrent-upnp-label" className="toggle-row-label">自动端口映射（UPnP / NAT-PMP）</span>
          <span id="torrent-upnp-note" className="toggle-row-note">
            让路由器把监听端口映射到外网，能连上更多分享者。路由器不支持时不影响使用。
          </span>
          <button type="button" role="switch" className="switch" aria-checked={portForwarding} aria-labelledby="torrent-upnp-label" aria-describedby="torrent-upnp-note" disabled={engineDown} {...inFlight(busy, () => setPortForwarding(!portForwarding))}>
            <span className="switch-knob" aria-hidden="true" />
          </button>
        </label>

        <div className="field">
          <label htmlFor="torrent-listen-port" className="field-label">
            监听端口
          </label>
          <input id="torrent-listen-port" className="input torrent-port" type="text" inputMode="numeric" value={listenPort} onChange={(event) => setListenPort(event.target.value)} spellCheck={false} autoComplete="off" disabled={engineDown} readOnly={busy} aria-describedby="torrent-port-note" />
          <p id="torrent-port-note" className="field-note">
            0–65535；填 0 由系统随机分配。改动后需要重启 tomoru 才生效。
          </p>
        </div>

        <label className="toggle-row">
          <span id="torrent-default-trackers-label" className="toggle-row-label">使用内置公共 tracker（{torrent.defaultTrackers.length} 条）</span>
          <span id="torrent-default-trackers-note" className="toggle-row-note">
            tracker 只回答「谁在分享这个种子」，不存内容。索引站给的磁力常常不带 tracker，只靠 DHT 找元数据要几十秒到几分钟，带上公共 tracker 通常几秒。默认开启。
          </span>
          <button type="button" role="switch" className="switch" aria-checked={useDefaultTrackers} aria-labelledby="torrent-default-trackers-label" aria-describedby="torrent-default-trackers-note" disabled={engineDown} {...inFlight(busy, () => setUseDefaultTrackers(!useDefaultTrackers))}>
            <span className="switch-knob" aria-hidden="true" />
          </button>
        </label>
        {useDefaultTrackers && (
          <ul className="torrent-default-trackers" aria-label="内置 tracker 列表" style={mono}>
            {torrent.defaultTrackers.map((tracker) => (
              <li key={tracker}>{tracker}</li>
            ))}
          </ul>
        )}

        <label className="toggle-row">
          <span id="torrent-auto-update-trackers-label" className="toggle-row-label">自动更新公共 tracker</span>
          <span id="torrent-auto-update-trackers-note" className="toggle-row-note">
            定期获取最新可用的公共 tracker 列表，加速冷门或老旧种子找分享者。默认开启。
          </span>
          <button
            type="button"
            role="switch"
            className="switch"
            aria-checked={autoUpdateTrackers}
            aria-labelledby="torrent-auto-update-trackers-label"
            aria-describedby="torrent-auto-update-trackers-note"
            disabled={engineDown}
            {...inFlight(busy, () => setAutoUpdateTrackers(!autoUpdateTrackers))}
          >
            <span className="switch-knob" aria-hidden="true" />
          </button>
        </label>

        <div className="field">
          <label htmlFor="torrent-trackers" className="field-label">
            追加 tracker
          </label>
          <textarea id="torrent-trackers" className="input torrent-trackers" rows={4} value={trackersText} onChange={(event) => setTrackersText(event.target.value)} spellCheck={false} autoComplete="off" disabled={engineDown} readOnly={busy} aria-describedby="torrent-trackers-note" style={mono} />
          <p id="torrent-trackers-note" className="field-note">
            一行一个，在内置组之外追加；两者都关/留空即只用 DHT / PEX 找分享者。填的地址只会补给公开种子（给私有站种子补公共 tracker 会导致封号）。
          </p>
        </div>

        <div className="field">
          <label htmlFor="torrent-peer-filter-rule-url" className="field-label">
            Peer 过滤规则地址
          </label>
          <input
            id="torrent-peer-filter-rule-url"
            className="input"
            type="url"
            value={peerFilterRuleUrl}
            placeholder="https://example.com/peer-filter.txt"
            onChange={(event) => setPeerFilterRuleUrl(event.target.value)}
            spellCheck={false}
            autoComplete="off"
            disabled={engineDown}
            readOnly={busy}
            aria-describedby="torrent-peer-filter-rule-url-note"
            style={mono}
          />
          <p id="torrent-peer-filter-rule-url-note" className="field-note">
            可选，填写远程 Peer 过滤规则列表的 https:// 地址；留空仅使用内置规则。
          </p>
        </div>

        <div className="field">
          <label htmlFor="torrent-download-dir" className="field-label">
            下载目录
          </label>
          <div className="torrent-download-dir-row">
            <input id="torrent-download-dir" className="input" type="text" value={downloadDir} placeholder={saved.downloadDirIsDefault ? saved.downloadDir : '留空使用默认目录'} onChange={(event) => setDownloadDir(event.target.value)} spellCheck={false} autoComplete="off" disabled={engineDown} readOnly={busy} aria-describedby="torrent-download-dir-note" />
            <button
              ref={browseRef}
              type="button"
              className="btn btn--sm"
              aria-expanded={browsingDir && !engineDown}
              aria-controls={browsingDir && !engineDown ? browsePanelId : undefined}
              disabled={engineDown}
              {...inFlight(browseBusy, () => void handleBrowseDir())}
            >
              {pickingDir ? '打开中…' : '浏览…'}
            </button>
          </div>
          {browsingDir && !engineDown && (
            <FolderBrowser
              id={browsePanelId}
              chooseLabel="选择这个文件夹"
              hint="先点进要保存下载文件的文件夹"
              onChoose={handleChooseDir}
              onCancel={closeBrowser}
              busy={busy}
            />
          )}
          <p id="torrent-download-dir-note" className="field-note">
            在磁力栏点「下载」后，整个种子完整下到这里，下完自动加进媒体库；没下完的部分放在里面的 .nagare-incomplete，不会进库。留空使用默认目录，改动只影响之后的新下载。与边下边播的缓存无关。
          </p>
        </div>

        <div className="form-actions">
          <button type="submit" className="btn btn--primary" disabled={engineDown} {...inFlight(busy)}>
            {state.phase === 'busy' && state.action === 'save' ? '保存中 …' : '保存'}
          </button>
          {dirty && torrent.enabled && <span className="result result--warn torrent-dirty">有未保存的改动</span>}
        </div>

        {restartRequired && (
          <p className="callout" role="alert">
            <Icon name="alert" size={16} />
            <span>
              端口 / 映射的改动已保存，<b>重启 tomoru 后生效</b>。
            </span>
          </p>
        )}
      </form>

      <hr className="info-panel-rule" />
      <h4 className="info-panel-subtitle">边下边播的缓存</h4>
      <dl className="kv-list">
        <dt>缓存占用</dt>
        <dd style={mono}>{formatBytes(saved.cacheBytes)}</dd>
        <dt>缓存目录</dt>
        <dd style={mono}>{saved.cacheDir === '' ? '（未设置）' : saved.cacheDir}</dd>
      </dl>
      <div className="form-actions">
        <button type="button" className="btn btn--sm btn--danger" disabled={engineDown} {...inFlight(busy, handleClearCache)}>
          {state.phase === 'busy' && state.action === 'clear' ? '清空中 …' : '清空缓存'}
        </button>
        <span className="info-panel-note torrent-cache-note">停止播放即删除该种子的分片，启动与退出时各清空一次；这个按钮用于手动清掉残留。</span>
      </div>

      <p className={view === null ? 'result' : `result result--${view.tone}`} style={mono} role="status" aria-live="polite">
        {view?.text}
      </p>
    </section>
  )
}

/** 用户自己填的下载目录；用的是默认目录时为空串（输入框留空、默认值做占位） */
function customDownloadDir(settings: TorrentSettings): string {
  return settings.downloadDirIsDefault ? '' : settings.downloadDir
}

/** 一行一个，去掉首尾空白与空行 */
function parseTrackers(text: string): string[] {
  return text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '')
}

/** 合法端口 → 数值；非纯数字或越界 → null（调用方给出 PORT_HINT） */
function parsePort(raw: string): number | null {
  const trimmed = raw.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const value = Number(trimmed)
  return value <= 65535 ? value : null
}

/** 合法 Peer 过滤规则地址 → 清洗后的字符串（空串或 https:// 网址）；否则返回 null */
function validatePeerFilterRuleUrl(raw: string): string | null {
  const trimmed = raw.trim()
  if (trimmed === '') return ''
  if (trimmed.length > MAX_PEER_FILTER_URL_LEN) return null
  if (!/^https:\/\/[^/?#\s]/i.test(trimmed)) return null
  const authority = trimmed.slice('https://'.length).split(/[/?#]/, 1)[0]
  if (authority.includes('@')) return null
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'https:' || parsed.hostname === '') return null
    if (parsed.username !== '' || parsed.password !== '') return null
    return trimmed
  } catch {
    return null
  }
}

function actionView(state: ActionState): { tone: 'dim' | 'ok' | 'err'; text: string } | null {
  switch (state.phase) {
    case 'idle':
      return null
    case 'busy':
      return { tone: 'dim', text: state.action === 'save' ? '保存中 …' : '正在清空缓存 …' }
    case 'ok':
      return { tone: 'ok', text: state.text }
    case 'error':
      return { tone: 'err', text: state.message }
  }
}
