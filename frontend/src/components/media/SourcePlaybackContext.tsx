import { createContext, useContext, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { useTorrentPlayback } from '../torrent/TorrentPlayContext'
import {
  fetchPlayerStatus,
  fetchSourcePlugin,
  playSourceCandidate,
  streamSourceCandidates,
  type SourcePlaybackIdentity,
} from '../../lib/endpoints'
import type {
  PluginSource,
  SourceCandidate,
  SourcePluginView,
  SourceResolveRequest,
  TorrentPlayRequest,
} from '../../lib/endpoints'
import { errorText } from '../../lib/format'
import { candidateChineseScore } from './chineseSubtitles'
import { ZERO_PEER_ALERT_SECONDS } from '../torrent/TorrentStatusBar'
import { Icon } from '../ui/Icon'
import { catalogSeason, findFinishedBatch, finishedSeries, matchesResolvedEpisode } from './finishedBatch'
import { catalogIdentity } from './releaseEpisodes'
import type { MediaSummary } from './types'

const PLAYER_MONITOR_INTERVAL_MS = 1000

export interface SourcePlaybackRequest {
  media: Pick<MediaSummary, 'id' | 'bgmId' | 'title' | 'titleNative' | 'titleEnglish' | 'year' | 'status' | 'format' | 'titleRomaji'>
  episode: number
  episodeTitle?: string
}

export type SourcePlaybackPhase =
  | 'checking'
  | 'resolving'
  | 'starting'
  | 'playing'
  | 'fallback'
  | 'ready'
  | 'error'

export interface SourcePlaybackSession {
  phase: SourcePlaybackPhase
  request: SourcePlaybackRequest
  plugin?: SourcePluginView
  candidates: SourceCandidate[]
  sourceErrors: string[]
  attemptedIDs: string[]
  streamDone: boolean
  activeCandidateID?: string
  activeFileID?: string
  message?: string
}

export type SourcePlaybackState = { phase: 'idle' } | SourcePlaybackSession

interface SourcePlaybackValue {
  state: SourcePlaybackState
  busy: boolean
  resolve: (request: SourcePlaybackRequest) => void
  play: (candidate: SourceCandidate) => void
  cancelSearch: () => void
  dismissError: () => void
}

interface RuntimeSession {
  generation: number
  request: SourcePlaybackRequest
  controller: AbortController
  plugin?: SourcePluginView
  candidates: SourceCandidate[]
  sourceErrors: string[]
  failedSources: Set<string>
  attempted: Set<string>
  streamDone: boolean
  pending: boolean
  /**
   * 还能不能自动起播。mpv 打开过一次（或用户自己点了播放）就关掉，并且同时停止找源：
   * 否则用户关掉 mpv、或在线地址在 mpv 里加载失败之后，后到的候选会一条接一条地重新拉起 mpv。
   * 启动请求本身失败（mpv 还没打开）不算，照常自动试下一条；BT 在缓冲够了打开 mpv 之前
   * 没人分享、起播超时，也照常换下一条 BT。
   */
  auto: boolean
  /** 这次找源交给磁力引擎的那条 BT（locator 与 TorrentPlayState.magnet 同形）：只盯它的成败 */
  torrent?: { locator: string; candidateID: string; lastChance?: boolean }
  batch?: SourceCandidate
  /** 试过的种子（infohash 或种子地址）：不同来源报上来的同一个种子不重复试 */
  attemptedTorrents: Set<string>
  phase: SourcePlaybackPhase
  activeCandidateID?: string
  activeFileID?: string
  message?: string
}

const fallback: SourcePlaybackValue = {
  state: { phase: 'idle' }, busy: false, resolve: () => {}, play: () => {},
  cancelSearch: () => {}, dismissError: () => {},
}
const SourcePlaybackContext = createContext<SourcePlaybackValue | null>(null)

/**
 * 来源播放会话挂在根布局：关闭选集窗或切换页面不会丢掉
 * 尚未返回的候选与自动回退状态。
 */
export function SourcePlaybackProvider({ children }: { children: ReactNode }) {
  const torrent = useTorrentPlayback()
  const torrentRef = useRef(torrent)
  torrentRef.current = torrent
  const current = useRef<RuntimeSession | null>(null)
  const generation = useRef(0)
  const chooseNextRef = useRef<(session: RuntimeSession) => void>(() => {})
  const [state, setState] = useState<SourcePlaybackState>({ phase: 'idle' })

  function publish(session: RuntimeSession, phase?: SourcePlaybackPhase, message?: string): void {
    if (current.current !== session) return
    if (phase !== undefined) session.phase = phase
    if (message !== undefined) session.message = message
    setState({
      phase: session.phase,
      request: session.request,
      ...(session.plugin === undefined ? {} : { plugin: session.plugin }),
      candidates: [...session.candidates],
      sourceErrors: [...session.sourceErrors],
      attemptedIDs: [...session.attempted],
      streamDone: session.streamDone,
      ...(session.activeCandidateID === undefined ? {} : { activeCandidateID: session.activeCandidateID }),
      ...(session.activeFileID === undefined ? {} : { activeFileID: session.activeFileID }),
      ...(session.message === undefined ? {} : { message: session.message }),
    })
  }

  /** 不再继续找源：已收到的候选留在列表里。 */
  function stopSearch(session: RuntimeSession): void {
    session.streamDone = true
    session.controller.abort()
  }

  /** mpv 已经打开（或用户自己点了一条）：之后不再自动起播，也不再继续找源。 */
  function stopAutoplay(session: RuntimeSession): void {
    session.auto = false
    stopSearch(session)
  }

  /** 这条候选没能用上：还在自动阶段就试下一条，否则停下来等用户在列表里换。 */
  function advance(session: RuntimeSession, autoMessage: string, manualMessage: string): void {
    if (session.auto) {
      publish(session, 'fallback', autoMessage)
      chooseNextRef.current(session)
    } else {
      publish(session, 'ready', manualMessage)
    }
  }

  async function attemptOnline(session: RuntimeSession, candidate: SourceCandidate): Promise<void> {
    if (current.current !== session) return
    session.pending = true
    session.attempted.add(candidate.id)
    session.activeCandidateID = candidate.id
    session.activeFileID = undefined
    publish(session, 'starting', `正在尝试 ${candidateLabel(candidate, session.plugin?.sources ?? [])}`)
    try {
      const result = await playSourceCandidate(
        candidate, playbackTitle(candidate, session.request), session.request.episode, playbackIdentity(session.request),
      )
      if (current.current !== session || session.activeCandidateID !== candidate.id) return
      if (!result.fileId) throw new Error('后端未返回播放会话标识')
      session.pending = false
      session.activeFileID = result.fileId
      stopAutoplay(session)
      publish(session, 'playing', `正在播放 ${candidateLabel(candidate, session.plugin?.sources ?? [])}，已停止继续找源`)
    } catch (err) {
      if (current.current !== session || session.activeCandidateID !== candidate.id) return
      session.pending = false
      session.activeCandidateID = undefined
      session.activeFileID = undefined
      session.sourceErrors.push(`${candidateLabel(candidate, session.plugin?.sources ?? [])}：${errorText(err, '播放启动失败')}`)
      advance(session, '当前在线候选失败，正在尝试下一条', '这条候选启动失败，可在列表中换一条')
    }
  }

  function startTorrent(session: RuntimeSession, candidate: SourceCandidate): void {
    const locator = candidate === session.batch && candidate.transport.torrentUrl
      ? { torrentUrl: candidate.transport.torrentUrl }
      : candidateTorrentLocator(candidate)
    session.attempted.add(candidate.id)
    if (locator === null) {
      session.sourceErrors.push(`${candidateLabel(candidate, session.plugin?.sources ?? [])}：缺少可用的 BT 入口`)
      session.activeCandidateID = undefined
      advance(session, '无法使用这条 BT 候选，正在尝试下一条', '这条 BT 候选缺少可用的入口，可在列表中换一条')
      return
    }
    const key = torrentKey(candidate)
    if (key !== null) session.attemptedTorrents.add(key)
    // 找源到此为止。mpv 要等缓冲够了才打开：在那之前这条没人分享、起播超时，自动阶段还能换下一条 BT
    stopSearch(session)
    session.pending = false
    session.activeFileID = undefined
    session.activeCandidateID = candidate.id
    session.torrent = { locator: 'magnet' in locator ? locator.magnet : locator.torrentUrl, candidateID: candidate.id }
    const title = playbackTitle(candidate, session.request)
    // 作品身份随磁力播放留在本机：弹幕匹配据此校验没有认成别的作品（与在线候选同一套）
    const identity = catalogIdentity(session.request.media)
    const season = session.batch || (session.auto && finishedSeries(session.request.media))
      ? catalogSeason(identity.titles ?? []) : undefined
    const torrentRequest: TorrentPlayRequest = {
      ...locator, title, episodeHint: session.request.episode, ...identity,
      ...(season ? { seasonHint: season } : { suggestedFileIndex: candidate.transport.fileIndex }),
    }
    torrentRef.current.play(
      torrentRequest,
      title,
    )
    publish(session, 'playing', `${session.auto && !session.batch ? '已回退到' : '正在打开'} ${candidateLabel(candidate, session.plugin?.sources ?? [])}`)
  }

  /** 下一条还没试过的 BT：同一个种子从几个来源各报一次的，只试一次 */
  function nextTorrentCandidate(session: RuntimeSession): SourceCandidate | undefined {
    return sortCandidates(session.candidates).find(candidate => {
      if (candidate.transport.type !== 'torrent' || session.attempted.has(candidate.id)) return false
      if (candidate.transport.torrentUrl && session.attemptedTorrents.has(candidate.transport.torrentUrl)) return false
      if (!matchesResolvedEpisode(candidate, session.request)) return false
      const key = torrentKey(candidate)
      return key === null || !session.attemptedTorrents.has(key)
    })
  }

  function chooseNext(session: RuntimeSession): void {
    if (current.current !== session || !session.auto || session.pending || session.activeFileID !== undefined) return
    const candidates = sortCandidates(session.candidates.filter(candidate => !session.attempted.has(candidate.id)))
    const online = candidates.filter(candidate => candidate.transport.type !== 'torrent')
    const nextOnline = session.streamDone
      ? online[0]
      : online.find(candidate => candidate.matchConfidence >= 0.8 && (
        candidate.tier <= 1 || (session.plugin?.sources ?? []).every(source =>
          !source.enabled || source.kind !== 'web' || source.tier >= candidate.tier || session.failedSources.has(source.id),
        )
      ))
    if (nextOnline !== undefined) {
      void attemptOnline(session, nextOnline)
      return
    }
    if (!session.streamDone) {
      publish(session, 'resolving', '正在等待高优先级在线候选')
      return
    }
    const nextTorrent = nextTorrentCandidate(session)
    if (nextTorrent !== undefined) {
      startTorrent(session, nextTorrent)
      return
    }
    const message = session.candidates.length === 0
      ? '所有来源都没有返回可播候选'
      : '所有候选都已尝试，可在列表中手动重试'
    publish(session, session.sourceErrors.length > 0 ? 'error' : 'ready', message)
  }
  chooseNextRef.current = chooseNext

  function resolve(request: SourcePlaybackRequest, failedBatch?: SourceCandidate): void {
    current.current?.controller.abort()
    const controller = new AbortController()
    const session: RuntimeSession = {
      generation: ++generation.current, request, controller, candidates: [], sourceErrors: [],
      failedSources: new Set(),
      attempted: new Set(), attemptedTorrents: new Set(), streamDone: false, pending: false, auto: true, phase: 'checking',
      message: '正在检查本地来源插件',
    }
    if (failedBatch) {
      if (failedBatch.transport.torrentUrl) session.attemptedTorrents.add(failedBatch.transport.torrentUrl)
      const key = torrentKey(failedBatch)
      if (key) session.attemptedTorrents.add(key)
    }
    current.current = session
    publish(session)
    void (async () => {
      try {
        const plugin = await fetchSourcePlugin(controller.signal)
        if (current.current !== session || controller.signal.aborted) return
        session.plugin = plugin
        if (!plugin.config.enabled || plugin.status.phase !== 'ready') {
          session.streamDone = true
          publish(session, 'error', '本地来源插件尚未就绪，请先到设置页完成配置')
          return
        }
        publish(session, 'resolving', '正在从已启用来源查找候选')
        const { media } = request
        if (!failedBatch && finishedSeries(media) &&
            plugin.status.manifest?.capabilities.includes('bt_releases')) {
          try {
            const batch = await findFinishedBatch(request, plugin.sources, controller.signal)
            if (current.current !== session || controller.signal.aborted) return
            if (batch) {
              session.batch = batch
              session.candidates.push(batch)
              startTorrent(session, batch)
              return
            }
          } catch (error) {
            if (current.current !== session || controller.signal.aborted) return
            session.sourceErrors.push(errorText(error, '合集搜索失败'))
          }
        }
        await streamSourceCandidates(resolveRequest(request), event => {
          if (current.current !== session || controller.signal.aborted) return
          if (event.event === 'candidate') {
            if (!session.candidates.some(candidate => candidate.id === event.candidate.id)) {
              session.candidates.push(event.candidate)
            }
            publish(session)
            chooseNext(session)
          } else if (event.event === 'source_error') {
            session.failedSources.add(event.sourceId)
            session.sourceErrors.push(`${sourceName(plugin.sources, event.sourceId)}：${sourceErrorText(event.category, event.message)}`)
            publish(session)
            chooseNext(session)
          } else if (event.event === 'done') {
            session.streamDone = true
            publish(session)
            chooseNext(session)
          }
        }, controller.signal)
      } catch (err) {
        if (current.current !== session || controller.signal.aborted) return
        session.streamDone = true
        session.sourceErrors.push(errorText(err, '候选流中断'))
        publish(session, 'fallback', '候选流中断，正在尝试已收到的候选')
        chooseNext(session)
      }
    })()
  }

  function play(candidate: SourceCandidate): void {
    const session = current.current
    if (session === null || session.pending) return
    // 用户自己挑的这一条：失败了也只提示，不替用户接着往下试
    stopAutoplay(session)
    session.attempted.delete(candidate.id)
    session.activeFileID = undefined
    session.activeCandidateID = candidate.id
    if (candidate.transport.type === 'torrent') startTorrent(session, candidate)
    else void attemptOnline(session, candidate)
  }

  function cancelSearch(): void {
    const session = current.current
    if (session === null) return
    session.controller.abort()
    session.streamDone = true
    if (session.activeFileID === undefined && !session.pending) {
      publish(session, 'ready', '已停止继续找源，已收到的候选仍可手动播放')
    } else {
      publish(session)
    }
  }

  function dismissError(): void {
    const session = current.current
    if (session === null || session.phase !== 'error') return
    publish(session, 'ready')
  }

  useEffect(() => () => current.current?.controller.abort(), [])

  // 盯住交给磁力引擎的那条 BT：mpv 打开前没人分享、起播失败，自动阶段换下一条；手动点的只提示
  const torrentState = torrent.state
  const torrentZeroPeers = torrent.zeroPeerSeconds
  useEffect(() => {
    const session = current.current
    const watched = session?.torrent
    if (session == null || watched === undefined) return
    // 已经不归这次找源管：用户在状态条取消了，或在磁力栏另点了一条
    if (torrentState.phase === 'idle' || torrentState.magnet !== watched.locator) {
      session.torrent = undefined
      session.auto = false
      if (torrentState.phase === 'idle') {
        session.activeCandidateID = undefined
        publish(session, 'ready', '磁力播放已停止，可在列表中换一条')
      }
      return
    }
    // mpv 打开了，或者要用户在种子的文件列表里挑：都不再替用户换
    if (torrentState.phase === 'streaming' || torrentState.phase === 'selecting') {
      session.torrent = undefined
      session.auto = false
      return
    }
    const reason = torrentState.phase === 'error' ? torrentState.message
      : torrentZeroPeers >= ZERO_PEER_ALERT_SECONDS ? `${ZERO_PEER_ALERT_SECONDS} 秒内没有连接到任何分享者` : null
    if (reason === null) return
    const label = candidateLabelByID(session, watched.candidateID)
    if (!session.auto) {
      session.torrent = undefined
      session.activeCandidateID = undefined
      session.sourceErrors.push(`${label}：${reason}`)
      publish(session, 'ready', '这条 BT 没能起播，可以在 BT 栏换一条')
      return
    }
    if (session.batch) {
      const batch = session.batch
      session.torrent = undefined
      publish(session, 'fallback', '合集未能起播，正在查找其他来源')
      void torrentRef.current.cancel().then(() => {
        if (current.current === session && session.auto) resolve(session.request, batch)
      }).catch(error => {
        if (current.current === session) publish(session, 'error', errorText(error, '停止合集播放失败'))
      })
      return
    }
    const next = nextTorrentCandidate(session)
    if (next === undefined) {
      // 最后一条：没人分享就接着等（分享者可能只是来得慢），起播失败才收手
      if (torrentState.phase === 'error') {
        session.torrent = undefined
        session.activeCandidateID = undefined
        session.sourceErrors.push(`${label}：${reason}`)
        publish(session, 'ready', '所有 BT 候选都没能起播，可以稍后重试，或到磁力栏换一条')
      } else if (!watched.lastChance) {
        watched.lastChance = true
        publish(session, 'playing', `这是最后一条 BT 候选，继续等分享者：${label}`)
      }
      return
    }
    session.sourceErrors.push(`${label}：${reason}`)
    session.torrent = undefined
    session.activeCandidateID = undefined
    publish(session, 'fallback', `${label} 没能起播，正在换下一条 BT`)
    startTorrent(session, next)
  }, [torrentState, torrentZeroPeers])

  const activeFileID = state.phase === 'idle' ? undefined : state.activeFileID
  useEffect(() => {
    if (activeFileID === undefined) return
    let disposed = false
    let inFlight = false
    const tick = async () => {
      if (disposed || inFlight) return
      inFlight = true
      try {
        const player = await fetchPlayerStatus()
        if (disposed) return
        const session = current.current
        if (session === null || session.activeFileID !== activeFileID) return
        if (player.playbackFailure?.fileId === activeFileID) {
          // mpv 已经打开过：不再自动换下一条，否则每条加载不了的在线地址都会再弹一次 mpv
          session.sourceErrors.push(`${candidateLabelByID(session, session.activeCandidateID)}：${player.playbackFailure.reason}`)
          session.activeFileID = undefined
          session.activeCandidateID = undefined
          publish(session, 'ready', '在线播放失败，不会再自动打开新的播放窗口，可在列表中换一条')
        } else if (player.playing && player.fileId !== activeFileID) {
          session.activeFileID = undefined
          session.activeCandidateID = undefined
          publish(session, 'ready', '已切换到其他播放会话，自动回退已停止')
        } else if (!player.playing) {
          session.activeFileID = undefined
          session.activeCandidateID = undefined
          publish(session, 'ready', '播放已正常结束，仍可手动选择其他候选')
        }
      } catch {
        // 短暂读不到状态不应终止已启动的播放或自动回退会话。
      } finally {
        inFlight = false
      }
    }
    void tick()
    const timer = setInterval(() => { void tick() }, PLAYER_MONITOR_INTERVAL_MS)
    return () => { disposed = true; clearInterval(timer) }
  }, [activeFileID])

  const busy = state.phase !== 'idle' && (state.phase === 'checking' || state.phase === 'starting')
  return <SourcePlaybackContext.Provider value={{ state, busy, resolve, play, cancelSearch, dismissError }}>
    {children}
    {state.phase === 'error' && <div className="torrent-global-error" role="alert">
      <Icon name="alert" size={18} />
      <span>{state.message}</span>
      <a className="btn btn--sm" href="/settings#sources">打开来源设置</a>
      <button type="button" className="btn btn--sm" onClick={dismissError}>关闭</button>
    </div>}
  </SourcePlaybackContext.Provider>
}

export function useSourcePlayback(): SourcePlaybackValue {
  return useContext(SourcePlaybackContext) ?? fallback
}

function resolveRequest(request: SourcePlaybackRequest): SourceResolveRequest {
  const media = request.media
  const titles = [...new Set([media.title, media.titleNative, media.titleEnglish]
    .filter((title): title is string => typeof title === 'string' && title.trim() !== '')
    .map(title => title.trim()))]
  const ids: Record<string, string> = { anilist: String(media.id) }
  if (media.bgmId !== undefined && media.bgmId > 0) ids.bgm = String(media.bgmId)
  return {
    schema: 'nagare-resolve-request/v1',
    subject: { ids, titles, ...(media.year === undefined ? {} : { year: media.year }) },
    episode: { number: String(request.episode), absolute: request.episode, ...(request.episodeTitle === undefined ? {} : { title: request.episodeTitle }) },
    preferences: { preferredTransports: ['hls', 'http', 'torrent'] },
  }
}

/**
 * 自动起播与候选列表共用的先后：来源档位 → 中文字幕 → 线路档位 → 匹配度 → 在线先于 BT → 清晰度 → 做种数。
 * 中文字幕排在档位之后：同一档里先挑有中文字幕的，但不会因此让 BT 抢在在线来源前面。
 */
export function sortCandidates(candidates: readonly SourceCandidate[]): SourceCandidate[] {
  const resolution = (value?: string) => Number(value?.match(/\d+/)?.[0] ?? 0)
  const chinese = new Map(candidates.map(candidate => [candidate, candidateChineseScore(candidate)]))
  return [...candidates].sort((a, b) =>
    a.tier - b.tier ||
    (chinese.get(b) ?? 1) - (chinese.get(a) ?? 1) ||
    (a.metadata.channelTier ?? 99) - (b.metadata.channelTier ?? 99) ||
    b.matchConfidence - a.matchConfidence ||
    Number(a.transport.type === 'torrent') - Number(b.transport.type === 'torrent') ||
    resolution(b.metadata.resolution) - resolution(a.metadata.resolution) ||
    (b.metadata.seeders ?? -1) - (a.metadata.seeders ?? -1),
  )
}

// 优先用目录里的作品标题：它就是 animego 自己的标题，在线媒体没有文件指纹时
// 弹幕只能靠这个关键词匹配；来源站点的标题写法（「第二季」/「Ⅱ」）经常对不上。
function playbackTitle(candidate: SourceCandidate, request: SourcePlaybackRequest): string {
  return request.media.title.trim() || candidate.match.subjectTitle?.trim() || ''
}

function playbackIdentity(request: SourcePlaybackRequest): SourcePlaybackIdentity {
  const primary = request.media.title.trim()
  const altTitles = [...new Set([request.media.titleNative, request.media.titleEnglish]
    .filter((title): title is string => typeof title === 'string' && title.trim() !== '')
    .map(title => title.trim())
    .filter(title => title !== primary))]
  return { anilistId: request.media.id, altTitles }
}

function candidateLabel(candidate: SourceCandidate, sources: PluginSource[]): string {
  const kind = candidate.transport.type === 'torrent' ? 'BT' : candidate.transport.type.toUpperCase()
  return [sourceName(sources, candidate.sourceId), candidate.metadata.resolution, kind].filter(Boolean).join(' · ')
}

function candidateLabelByID(session: RuntimeSession, id?: string): string {
  const candidate = session.candidates.find(item => item.id === id)
  return candidate === undefined ? '在线候选' : candidateLabel(candidate, session.plugin?.sources ?? [])
}

function sourceName(sources: PluginSource[], id: string): string {
  return sources.find(source => source.id === id)?.name ?? id
}

function sourceErrorText(category: string, fallback: string): string {
  const messages: Record<string, string> = {
    source_disabled: '来源已停用',
    interactive_required: '来源需要人工验证',
    search_timeout: '搜索来源超时',
    search_failed: '搜索来源失败',
    no_subject_match: '没有找到可靠的作品匹配',
    episode_not_found: '来源中没有这一集',
    episode_ambiguous: '来源中的集号无法确定',
    resolve_timeout: '解析播放地址超时',
    resolve_failed: '解析播放地址失败',
    browser_blocked: '浏览器解析被站点阻止',
    unsafe_redirect: '跳转越过了来源的安全边界',
    invalid_candidate: '来源返回的候选格式无效',
    cancelled: '查找已取消',
  }
  return messages[category] ?? fallback
}

/** 同一个种子的标识：infohash 优先，没有就用磁力里的 btih 或种子地址 */
function torrentKey(candidate: SourceCandidate): string | null {
  const transport = candidate.transport
  const hash = transport.infoHash ?? /btih:([0-9a-z]{32,40})/i.exec(transport.magnet ?? '')?.[1]
  if (hash) return hash.toLowerCase()
  return transport.torrentUrl ?? null
}

function candidateTorrentLocator(candidate: SourceCandidate): { magnet: string } | { torrentUrl: string } | null {
  if (candidate.transport.magnet) return { magnet: candidate.transport.magnet }
  if (!candidate.transport.infoHash) {
    return candidate.transport.torrentUrl ? { torrentUrl: candidate.transport.torrentUrl } : null
  }
  const params = new URLSearchParams({ xt: `urn:btih:${candidate.transport.infoHash}` })
  for (const tracker of candidate.transport.trackers ?? []) params.append('tr', tracker)
  return { magnet: `magnet:?${params.toString()}` }
}
