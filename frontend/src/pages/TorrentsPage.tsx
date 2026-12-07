import { useCallback, useEffect, useRef, useState } from 'react'
import { UnauthorizedNotice } from '../components/UnauthorizedNotice'
import { PageBack } from '../components/shell/PageBack'
import { DownloadsPanel } from '../components/torrent/DownloadsPanel'
import { ApiAuthError } from '../lib/api'
import { inFlight } from '../lib/busy'
import { fetchTorrentStatus, stopTorrent } from '../lib/endpoints'
import { errorText, formatBytes, formatRate } from '../lib/format'
import { mono } from '../theme'
import type { TorrentStatus } from '../lib/endpoints'
import '../components/catalog/catalog.css'
import '../styles/panels.css'
// 进度条 .torrent-bar 与下载列表共用，样式写在下载列表那边：这里显式引入，不靠 DownloadsPanel 碰巧也在页面上
import '../components/torrent/downloads.css'
import './torrents.css'

/**
 * `/torrents` 磁力下载页。
 *
 * 以整部下载（`/api/downloads`）为主内容：用户点了「下载」的种子完整下到下载目录、下完自动进媒体库。
 * 边下边播的当前会话（`/api/torrent/status`）仅在活跃或出错时以紧凑横幅出现在列表上方，
 * 空闲时不占视觉空间，同时保留常驻的 `role="status"` 播报节点供读屏即时朗读错误。
 */

/** 轮询间隔：与播放流程里的状态条同频，1 秒 */
const POLL_MS = 1000

export function TorrentsPage() {
  const [status, setStatus] = useState<TorrentStatus | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [unauthorized, setUnauthorized] = useState(false)
  const [busy, setBusy] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null)

  const poll = useCallback(async () => {
    try {
      const s = await fetchTorrentStatus()
      setStatus(s)
      setError(null)
    } catch (err) {
      if (err instanceof ApiAuthError) {
        setUnauthorized(true)
        return
      }
      // 引擎起不来时这个端点会 503：如实显示，不要静默成「没有任务」
      setError(errorText(err, '读取磁力状态失败'))
      setStatus(null)
    }
  }, [])

  useEffect(() => {
    let alive = true
    const tick = async () => {
      await poll()
      if (alive) timer.current = setTimeout(() => void tick(), POLL_MS)
    }
    void tick()
    return () => {
      alive = false
      if (timer.current !== null) clearTimeout(timer.current)
    }
  }, [poll])

  async function handleStop(): Promise<void> {
    setBusy(true)
    try {
      await stopTorrent()
      await poll()
    } catch (err) {
      setError(errorText(err, '停止失败'))
    } finally {
      setBusy(false)
    }
  }

  if (unauthorized) return <UnauthorizedNotice />

  const streamingVisible = status?.active === true || error !== null

  return (
    <main className="catalog-page torrents-page">
      <PageBack fallbackTo="/" />
      <DownloadsPanel
        streamingBanner={
          <section
            className={streamingVisible ? 'stream-section' : 'stream-section stream-section--idle'}
            aria-label="边下边播"
          >
            {/* 常驻的播报区：出错时才显示，平时是空的、视觉上藏着。跟着错误一起插进来的话，读屏多半念不出来 */}
            <p className={error === null ? 'visually-hidden' : 'result result--err'} role="status">
              {error}
            </p>
            {status?.active === true && (
              <StreamBanner status={status} busy={busy} onStop={() => void handleStop()} />
            )}
          </section>
        }
      />
    </main>
  )
}

function StreamBanner({
  status,
  busy,
  onStop,
}: {
  status: TorrentStatus
  busy: boolean
  onStop: () => void
}) {
  const pct = Math.round(status.progress * 100)
  const name = status.name ?? '（未取到种子名）'

  return (
    <div className="stream-banner">
      <div className="stream-banner-head">
        <div className="stream-banner-title-group">
          <span className="stream-live-pill">
            <span className="stream-live-dot" aria-hidden="true" />
            边下边播中
          </span>
          <h2 className="stream-banner-name" title={name}>
            {name}
          </h2>
        </div>
        <button type="button" className="btn btn--sm btn--danger" {...inFlight(busy, onStop)}>
          {busy ? '停止中…' : '停止播放'}
        </button>
      </div>

      {status.fileName !== undefined && (
        <p className="stream-banner-file" title={status.fileName}>
          {status.fileName}
        </p>
      )}

      {status.error !== undefined && (
        <p className="result result--err stream-banner-err" role="alert">
          {status.error}
        </p>
      )}

      <div
        className="torrent-bar"
        role="progressbar"
        aria-label="下载进度"
        aria-valuenow={pct}
        aria-valuemin={0}
        aria-valuemax={100}
      >
        <span className="torrent-bar-fill" style={{ width: `${pct}%` }} />
      </div>

      <div className="stream-banner-meta" style={mono}>
        <span>{pct}%</span>
        <span className="stream-meta-sep" aria-hidden="true">·</span>
        <span>↓ {formatRate(status.downRate)}</span>
        <span className="stream-meta-sep" aria-hidden="true">·</span>
        <span>↑ {formatRate(status.upRate)}</span>
        <span className="stream-meta-sep" aria-hidden="true">·</span>
        <span>分享者 {status.peers}（做种 {status.seeders}）</span>
        <span className="stream-meta-sep" aria-hidden="true">·</span>
        <span>缓存 {formatBytes(status.cacheBytes)}</span>
      </div>
    </div>
  )
}
