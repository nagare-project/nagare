import { EpisodeList } from '../library/EpisodeList'
import type { EpisodeViewMode } from '../library/EpisodeList'
import { buildEpisodeList } from '../library/episodeRows'
import { displayGroups } from '../library/displayGroups'
import { PlaybackSurface } from './PlaybackSurface'
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { ApiError, isAbortError } from '../../lib/api'
import { inFlight } from '../../lib/busy'
import { fetchLibrary, playFile, stopPlayer } from '../../lib/endpoints'
import type { LibraryCluster, LibraryData, LibraryItem } from '../../lib/endpoints'
import { fetchEpisodeOffset } from '../../lib/episodeOffset'
import type { EpisodeOffset } from '../../lib/episodeOffset'
import { clusterDisplayTitle, setAssociation } from '../../lib/associations'
import type { LibraryAssociation } from '../../lib/associations'
import { errorText, formatEpisode } from '../../lib/format'
import { Icon } from '../ui/Icon'
import { LibraryAnimeLink } from '../library/LibraryAnimeLink'
import { RouteLink } from '../catalog/RouteLink'
import { forgetLegacyChoice, isAssociatedWith, readLegacyChoice, resolveLocalCluster } from './localAssociation'
import type { LocalResolution } from './localAssociation'
import { mergeSeries } from '../../lib/librarySeries'
import type { MediaSummary } from './types'
import './media-play.css'

/** 自动确认关联的前端兜底超时（严格大于后端 2.5s 目录超时，避免并发竞态） */
const ASSOCIATE_TIMEOUT_MS = 4000

/** 只从实际库文件和进度选下一集，演示榜单的 watched 不参与播放。 */
export function nextLibraryEpisode(cluster: LibraryCluster): LibraryItem | undefined {
  const items = cluster.groups.flatMap(group => group.items)
  const episodes = items.filter(item => item.kind === 'main' || item.kind === 'movie' || item.kind === '')
    .sort((a, b) => (a.episode ?? Infinity) - (b.episode ?? Infinity))
  return episodes.find(item => item.progress && item.progress.positionSec > 0 && !item.progress.completed)
    ?? episodes.find(item => !item.progress?.completed) ?? episodes[0]
}

/** 作品页 hero 上的主按钮：本地有可播的下一集时才有 */
export interface LocalPrimary {
  /** 「继续看第 N 集」/「播放第 N 集」 */
  label: string
  /** 播放请求在途或媒体库还在读：按钮先禁用 */
  busy: boolean
  play: () => void
}

/** 主按钮上的字：看到一半的说「继续看」，其余说「播放」 */
export function primaryLabel(item: LibraryItem): string {
  const verb = item.progress && item.progress.positionSec > 0 && !item.progress.completed ? '继续看' : '播放'
  return item.episode === null ? verb : `${verb}第 ${item.episode} 集`
}

/**
 * 目录作品页的本地播放。本地作品分组与这部作品的对应关系存在后端（媒体库的作品关联）：
 * 认定过、或扫描后自动认出是这部作品的分组直接显示真实剧集 —— 同一部番的几个版本
 * （不同字幕组、不同文件夹）合并成一张剧集表，同一集的其他版本挂在那一集下面。
 * 都没有时由用户挑一个，点播放时一并认定。自动认出的只代选、不自动播放，播放时才算用户确认
 * （认定的是那一集所在的分组）。
 */
export function MediaPlayButton({ media, onOpenChange = () => {}, inline = false, onPrimaryChange }: {
  media: MediaSummary
  onOpenChange?: (open: boolean) => void
  inline?: boolean
  /** 作品页 hero 接管主按钮时传：下一集变了就报一次（null = 没有可播的），内嵌的播放按钮不再画 */
  onPrimaryChange?: (primary: LocalPrimary | null) => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const requestVersion = useRef(0)
  const playing = useRef(false)
  const headingId = useId()
  const [library, setLibrary] = useState<LibraryData | null>(null)
  /** 选中的本地分组（同一部作品的多个版本一起选中） */
  const [selectedKeys, setSelectedKeys] = useState<string[]>([])
  const [query, setQuery] = useState(media.title)
  const [loading, setLoading] = useState(false)
  const [pending, setPending] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [launched, setLaunched] = useState(false)
  const [resume, setResume] = useState(false)
  /** 不挡播放的提示（比如对应关系没能保存） */
  const [notice, setNotice] = useState<string | null>(null)
  const [via, setVia] = useState<LocalResolution['via']>()
  const [view, setView] = useState<EpisodeViewMode>('list')
  const [dialogOpen, setDialogOpen] = useState(false)
  const [episodeOffset, setEpisodeOffset] = useState<EpisodeOffset | undefined>(undefined)
  const currentMedia = useRef(media.id)
  currentMedia.current = media.id
  const episodeOffsetRef = useRef<EpisodeOffset | undefined>(undefined)
  episodeOffsetRef.current = episodeOffset
  useEffect(() => () => { requestVersion.current++ }, [])

  useEffect(() => {
    setEpisodeOffset(undefined)
    if (!inline && !dialogOpen) return
    const controller = new AbortController()
    const targetId = media.id
    fetchEpisodeOffset(targetId, controller.signal).then(
      (data) => {
        if (!controller.signal.aborted && currentMedia.current === targetId) setEpisodeOffset(data)
      },
      () => {},
    )
    return () => controller.abort()
  }, [media.id, inline, dialogOpen])

  /**
   * 认定 cluster 就是这部作品。只发请求、不碰界面状态（调用方核对过请求版本再改界面）。
   * 后端在这个分组有文件正在播放时会拒绝（409）：用户点了播放时（stopIfPlaying）先停掉再试一次，
   * 反正马上就要换成新的这一集；只是打开页面时的迁移不去动正在放的东西。
   */
  async function associate(cluster: LibraryCluster, stopIfPlaying: boolean): Promise<{ association: LibraryAssociation | null } | { problem: string }> {
    const send = async () => {
      const controller = new AbortController()
      const timer = window.setTimeout(() => controller.abort(), ASSOCIATE_TIMEOUT_MS)
      try {
        return await setAssociation(
          cluster.clusterKey,
          { mode: 'manual', anilistId: media.id },
          { signal: controller.signal },
        )
      } finally {
        window.clearTimeout(timer)
      }
    }
    let failure: unknown
    try {
      return { association: await send() }
    } catch (err) {
      failure = err
    }
    if (stopIfPlaying && failure instanceof ApiError && failure.status === 409) {
      try {
        await stopPlayer()
        return { association: await send() }
      } catch (err) {
        failure = err
      }
    }
    if (isAbortError(failure)) {
      return { problem: '等待作品目录超时' }
    }
    console.error('保存作品对应关系失败', failure)
    return { problem: errorText(failure, '保存失败') }
  }

  /** 认定成功：删掉本机旧记录，把列表里那一项换成已认定（在当前列表上改，不拿旧快照整个盖回去） */
  function markAssociated(clusterKey: string, association: LibraryAssociation | null) {
    forgetLegacyChoice(media.id)
    setLibrary(current => current && { ...current, clusters: current.clusters.map(c => c.clusterKey === clusterKey ? { ...c, association: association ?? undefined, matched: undefined } : c) })
    setVia('manual')
  }

  /** skipAssociate：这次加载里已经试过认定、失败了，别再等一轮 */
  async function start(cluster: LibraryCluster, item: LibraryItem, version = requestVersion.current, skipAssociate = false) {
    if (playing.current) return
    playing.current = true
    setPending(item.fileId)
    setError(null)
    setLaunched(false)
    try {
      // 在这部作品的页面上播一个还没认定的本地作品，就是在确认它们是同一部：先认定再播放，
      // 弹幕与「看完」才会记到这部作品上。已经对应了别的作品的不在这里改（界面上也选不到，
      // 这里再挡一次过期的列表）。认定失败不挡播放，但要说清这一集会怎样。
      if (cluster.association === undefined && !skipAssociate) {
        const result = await associate(cluster, true)
        // 对话框关了、换了作品：不再启动播放
        if (version !== requestVersion.current) return
        if ('problem' in result) {
          setNotice(`没能记住这部作品对应的本地文件夹（${result.problem}）。这一集仍按文件名自动匹配，弹幕和看完的集数可能记到别的作品上。`)
        } else {
          markAssociated(cluster.clusterKey, result.association)
          setNotice(null)
        }
      }
      await playFile(item.fileId)
      if (version !== requestVersion.current) return
      setResume(true)
      setLaunched(true)
    } catch (err) {
      if (version === requestVersion.current) setError(errorText(err, '播放失败'))
    } finally {
      playing.current = false
      if (version === requestVersion.current) setPending(null)
    }
  }

  async function load(autoplay: boolean) {
    const version = ++requestVersion.current
    setLoading(true)
    setError(null)
    setLaunched(false)
    setLibrary(null)
    setSelectedKeys([])
    setNotice(null)
    setVia(undefined)
    try {
      const data = await fetchLibrary()
      if (version !== requestVersion.current) return
      const found = resolveLocalCluster(data, media.id, readLegacyChoice(media.id))
      if (found.dropLegacy) forgetLegacyChoice(media.id)
      let cluster = found.via === 'legacy' ? found.selected[0] : undefined
      let shown = data
      let migrationFailed = false
      if (cluster && found.via === 'legacy') {
        // 以前只记在这个浏览器里的选择：同步到后端。失败就先照旧用着，下次再试
        const result = await associate(cluster, false)
        if (version !== requestVersion.current) return
        if ('problem' in result) {
          migrationFailed = true
          setNotice(`以前在这个浏览器里选的本地作品还没能同步到媒体库（${result.problem}），下次打开时再试。`)
        } else {
          forgetLegacyChoice(media.id)
          const migrated: LibraryCluster = { ...cluster, association: result.association ?? undefined, matched: undefined }
          cluster = migrated
          shown = { ...data, clusters: data.clusters.map(c => c.clusterKey === migrated.clusterKey ? migrated : c) }
        }
      }
      // 迁移结束后才把列表摆出来：迁移期间列表可点的话，用户点了别的，选中项会在他手里跳回去
      setLibrary(shown)
      const keys = found.selected.map(c => c.clusterKey)
      const chosen = keys.map(key => shown.clusters.find(c => c.clusterKey === key)).filter((c): c is LibraryCluster => c !== undefined)
      if (chosen.length > 0) {
        setSelectedKeys(keys)
        setVia(found.via === 'legacy' && cluster?.association ? 'manual' : found.via)
        const merged = mergeSeries(chosen, { total: media.episodes, offset: episodeOffsetRef.current })
        const next = nextLibraryEpisode(merged.cluster)
        setResume(!!next?.progress?.positionSec && !next.progress.completed)
        // 自动认出的不算用户确认过：只代选，不自动播放。看的是下一集【所在的分组】认定过没有 ——
        // 认定过的版本旁边多了个自动认出的版本，不该让一键续播失效
        const owner = next ? merged.owner.get(next.fileId) ?? chosen[0]! : undefined
        if (autoplay && next && owner && (found.via === 'legacy' || isAssociatedWith(owner, media.id))) await start(owner, next, version, migrationFailed)
      } else if (found.legacyMissing) {
        setQuery('')
        setError('之前选择的本地作品已不在媒体库中，请重新选择。')
      }
    } catch (err) {
      if (version === requestVersion.current) setError(errorText(err, '读取媒体库失败'))
    } finally {
      if (version === requestVersion.current) setLoading(false)
    }
  }

  useEffect(() => {
    if (inline) void load(false)
  }, [inline, media.id])

  const chosen = useMemo(() => selectedKeys.map(key => library?.clusters.find(c => c.clusterKey === key)).filter((c): c is LibraryCluster => c !== undefined), [library, selectedKeys])
  const merged = useMemo(() => (chosen.length > 0 ? mergeSeries(chosen, { total: media.episodes, offset: episodeOffset }) : undefined), [chosen, media.episodes, episodeOffset])
  const selected = merged?.cluster
  /** 播放某个文件时要认定的是它所在的分组（合并显示时不一定是第一个） */
  const ownerOf = (item: LibraryItem) => merged?.owner.get(item.fileId) ?? chosen[0]!
  // 选中的里面有自动认出、还没确认的分组（用户自己从列表里挑的不算「自动认出」）
  const autoMatched = chosen.some(c => c.association === undefined && c.matched?.anilistId === media.id)
  const next = selected ? nextLibraryEpisode(selected) : undefined
  const localStat = useMemo(() => {
    if (!selected) return ''
    const { sections } = buildEpisodeList(selected, media)
    let localCount = 0
    let watchedCount = 0
    let totalCount = 0
    for (const section of sections) {
      for (const row of section.rows) {
        totalCount++
        if (row.kind === 'local') {
          localCount++
          if (row.item.progress?.completed) watchedCount++
        }
      }
    }
    const denom = totalCount > localCount ? totalCount : Math.max(localCount, media.episodes ?? 0)
    const stock = denom > localCount ? `已入库 ${localCount} / ${denom}` : `已入库 ${localCount} 集`
    return watchedCount > 0 ? `已看 ${watchedCount} · ${stock}` : stock
  }, [selected, media])
  const q = query.trim().toLocaleLowerCase()
  // 认定为这部作品的排在前面；文件夹名与认定的作品名都能搜到
  const visible = (library?.clusters ?? [])
    .filter(cluster => [cluster.title, clusterDisplayTitle(cluster)].some(t => t.toLocaleLowerCase().includes(q)))
    .sort((a, b) => Number(isAssociatedWith(b, media.id)) - Number(isAssociatedWith(a, media.id)))
  const busy = loading || pending !== null
  const heroPrimary = inline && onPrimaryChange !== undefined

  // hero 上的按钮点下去时要用最新的 start（选中的版本、请求版本都可能变了）：提交后同步进 ref，
  // 不在渲染时写 ref
  const playNext = useRef<(() => void) | null>(null)
  const reportPrimary = useRef(onPrimaryChange)
  useLayoutEffect(() => {
    reportPrimary.current = onPrimaryChange
    playNext.current = selected && next ? () => void start(ownerOf(next), next) : null
  })
  const primaryText = selected && next ? primaryLabel(next) : null
  useEffect(() => {
    if (!heroPrimary) return
    reportPrimary.current?.(primaryText === null ? null : { label: primaryText, busy, play: () => playNext.current?.() })
  }, [heroPrimary, primaryText, busy])
  useEffect(() => () => reportPrimary.current?.(null), [])

  return <>
    {!inline && <button type="button" className="discover-card-play" ref={trigger} aria-label={`${resume ? '继续观看' : '播放'} ${media.title}`}
      onClick={() => {
        if (playing.current) return
        setDialogOpen(true)
        dialog.current?.showModal()
        onOpenChange(true)
        setQuery(media.title)
        void load(true)
      }}><Icon name="play" size={24} style={{ fill: 'currentColor', strokeWidth: 0 }} />{resume ? '继续观看' : '播放'}</button>}
    <PlaybackSurface inline={inline} className="media-play-dialog" ref={dialog} aria-labelledby={inline ? undefined : headingId}
      onClose={() => { requestVersion.current++; setDialogOpen(false); setPending(null); trigger.current?.focus(); onOpenChange(false) }}
      onClick={event => { if (event.target === dialog.current) dialog.current.close() }}>
      <div className="media-play-body">
        {!inline && <button type="button" className="icon-button media-play-close" aria-label="关闭播放选集" onClick={() => dialog.current?.close()}><Icon name="close" /></button>}
        <p className="media-play-kicker">本地播放</p>
        {/* 作品页上外面已经有「剧集」区块标题与来源标签，内嵌时不再画一个大标题 */}
        {!inline && <h2 id={headingId}>{media.title}</h2>}
        {error && <p className="result result--err" role="alert">{error}</p>}
        {loading && !pending && <p className="result result--dim" role="status">正在读取媒体库…</p>}
        {pending && <p className="result result--dim" role="status">正在启动播放器…</p>}
        {launched && <p className="result result--ok" role="status">已交给 mpv 播放。</p>}
        {notice && <p className="result result--warn" role="status">{notice}</p>}
        {!library && !loading && <button type="button" className="btn" onClick={() => void load(false)}>重新读取</button>}

        {inline && library && !selected && <div className="media-play-empty">
          <p>把这部番的文件放进媒体库就能播。{library.clusters.length > 0 && '已经在媒体库里的，从下面选出对应的本地文件夹。'}</p>
          <RouteLink className="link" to="/library">去媒体库添加文件夹</RouteLink>
        </div>}
        {library && !selected && (!inline || library.clusters.length > 0) && <>
          <p className="media-play-hint">选择这部作品在媒体库中的版本，点播放时会记住你的选择（之后也可以在媒体库的作品页更改）。</p>
          <div className="media-play-search">
            <input type="text" inputMode="search" className="input" aria-label="查找本地作品" placeholder="输入本地作品名…" value={query} onChange={event => setQuery(event.target.value)} />
            {query && <button type="button" className="btn btn--sm" onClick={() => setQuery('')}>显示全部</button>}
          </div>
          {visible.length ? <ul className="media-play-choices" aria-label="媒体库里的本地作品">{visible.map(cluster => <li key={cluster.clusterKey}>
            <LocalChoice cluster={cluster} mediaId={media.id} onChoose={() => { setSelectedKeys([cluster.clusterKey]); setVia(isAssociatedWith(cluster, media.id) ? 'manual' : undefined); setError(null); setNotice(null) }} />
          </li>)}</ul> : <p className="media-play-hint" role="status">{library.clusters.length ? '没有找到同名的本地作品。可以显示全部，按文件夹中的名称选择。' : '媒体库里还没有视频，请先导入本地文件。'}</p>}
          {!inline && <RouteLink className="link" to="/library">管理媒体库</RouteLink>}
        </>}
        {selected && <>
          {inline ? (
            <div className="episode-toolbar">
              <div className="episode-toolbar-pill">
                <Icon name="folder" size={15} />
                <h3 className="episode-toolbar-title">{clusterDisplayTitle(selected)}</h3>
                {chosen.length > 1 && <small>{chosen.length} 个版本</small>}
              </div>
              <LibraryAnimeLink clusterKey={selected.clusterKey} className="link episode-toolbar-action">在媒体库中打开</LibraryAnimeLink>
              <button type="button" className="episode-toolbar-action episode-toolbar-action--quiet" {...inFlight(busy, () => { setSelectedKeys([]); setQuery(''); setLaunched(false); setNotice(null) })}>更换作品</button>
              <div className="episode-toolbar-right">
                {localStat && <span className="episode-toolbar-stat">{localStat}</span>}
                <div className="view-switch" role="group" aria-label="视图切换">
                  <button type="button" className="view-switch-btn" aria-pressed={view === 'list'} aria-label="列表视图" title="列表视图" onClick={() => setView('list')}>
                    <Icon name="lists" size={16} />
                  </button>
                  <button type="button" className="view-switch-btn" aria-pressed={view === 'grid'} aria-label="网格视图" title="网格视图" onClick={() => setView('grid')}>
                    <Icon name="grid" size={16} />
                  </button>
                </div>
              </div>
            </div>
          ) : (
            <div className="media-play-selection">
              <div className="media-play-selection-title"><h3>{clusterDisplayTitle(selected)}</h3>{autoMatched && via !== 'legacy' && <p className="media-play-via">自动认出的本地作品，播放时会记住</p>}</div>
              <LibraryAnimeLink clusterKey={selected.clusterKey} className="btn btn--sm">在媒体库中打开</LibraryAnimeLink>
              <button type="button" className="btn btn--sm" {...inFlight(busy, () => { setSelectedKeys([]); setQuery(''); setLaunched(false); setNotice(null) })}>更换作品</button>
            </div>
          )}
          {inline && autoMatched && via !== 'legacy' && <p className="media-play-via">自动认出的本地作品，播放时会记住</p>}
          {chosen.length > 1 && <p className="media-play-versions">本地有 {chosen.length} 个版本，同一集的其他版本列在那一集下面：{chosen.map((c, i) => <span key={c.clusterKey}>{i > 0 && '、'}<LibraryAnimeLink clusterKey={c.clusterKey} className="link">{c.title}（{c.episodeCount} 集）</LibraryAnimeLink></span>)}</p>}
          {next && !heroPrimary && <button type="button" className="btn btn--primary" {...inFlight(busy, () => void start(ownerOf(next), next))}>
            <Icon name="play" size={18} />{next.progress?.positionSec && !next.progress.completed ? '继续观看' : '播放'} {next.episode === null ? next.fileName : `第 ${formatEpisode(next.episode)} 集`}
          </button>}
          {inline ? <EpisodeList cluster={selected} catalog={media} next={next} pending={busy} versions={merged?.versions} view={view} onPlay={item => void start(ownerOf(item), item)} /> : displayGroups(selected).map(group => <section className="media-play-group" key={group.groupKey}>
            <h4>{group.label || '剧集'}</h4><ul className="media-play-choices">{group.items.flatMap(item => [{ item, label: '' }, ...(merged?.versions.get(item.fileId) ?? [])]).map(({ item, label }) => <li key={item.fileId}>
              {/* 名字就是可见的文件名（前面补一句「播放第 N 集：」）：另写 aria-label 的话，语音控制按看到的字点不到它 */}
              <button type="button" className="media-play-episode" {...inFlight(busy, () => void start(ownerOf(item), item))}>
                <span aria-hidden="true">{item.episode === null ? '—' : formatEpisode(item.episode)}</span><span><span className="visually-hidden">{item.episode === null ? '播放 ' : `播放第 ${formatEpisode(item.episode)} 集：`}</span>{label ? `其他版本（${label}）：${item.fileName}` : item.fileName}</span><Icon name="play" size={18} />
              </button>
            </li>)}</ul>
          </section>)}
          {!selected.groups.some(group => group.items.length) && <p className="media-play-hint" role="status">这部作品中没有可播放的文件，请更换作品或重新扫描媒体库。</p>}
        </>}
        {inline && library && !selected && <section className="media-play-catalog" aria-labelledby={`${headingId}-catalog`}>
          <h3 id={`${headingId}-catalog`}>剧集资料</h3>
          {/* 媒体库里有作品、只是还没选出哪一个是这部：说不准哪一集库里没有，只列目录资料 */}
          {library.clusters.length > 0 && <p className="media-play-hint">选择并关联本地作品后，可查看剧集的入库情况。</p>}
          <EpisodeList catalog={media} pending={busy} unlinked={library.clusters.length > 0} onPlay={() => {}} />
        </section>}
      </div>
    </PlaybackSurface>
  </>
}

/** 选本地作品的一项。已经对应了别的作品（或标为不是目录作品）的分组不在这里改，指到它的作品页去 */
function LocalChoice({ cluster, mediaId, onChoose }: { cluster: LibraryCluster; mediaId: number; onChoose: () => void }) {
  const meta = `${cluster.season === null ? '' : `第 ${cluster.season} 季 · `}${cluster.episodeCount} 集`
  const { association } = cluster
  const title = clusterDisplayTitle(cluster)
  // 认出了作品时标题是作品名：两个文件夹认成同一部会长得一模一样，附上文件夹原名才分得清
  const folder = title !== cluster.title ? `文件夹：${cluster.title} · ` : ''
  if (association && !isAssociatedWith(cluster, mediaId)) {
    const taken = association.mode === 'none' ? '已标为不是目录里的作品' : `已对应「${association.title || `作品 ${association.anilistId}`}」`
    return <div className="media-play-choice media-play-choice--taken">
      <Icon name="folder" size={20} /><span>{title}<small>{folder}{meta} · {taken}</small></span>
      <LibraryAnimeLink clusterKey={cluster.clusterKey} className="link">去<span className="visually-hidden">「{title}」的</span>作品页更改<span className="visually-hidden">对应作品</span></LibraryAnimeLink>
    </div>
  }
  // 没认过的：说出自动匹配到了谁 —— 同名文件夹分属不同季时，这是挑对的唯一线索
  const hint = isAssociatedWith(cluster, mediaId) ? '已对应这部作品'
    : cluster.matched?.anilistId === mediaId ? '自动匹配到这部作品'
    : cluster.matched ? `自动匹配到「${cluster.matched.title || `作品 ${cluster.matched.anilistId}`}」` : ''
  return <button type="button" className="media-play-choice" onClick={onChoose}>
    <Icon name="folder" size={20} /><span>{title}<small>{folder}{meta}{hint && ` · ${hint}`}</small></span><Icon name="right" size={18} />
  </button>
}
