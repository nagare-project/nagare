import { useState } from 'react'
import { inFlight } from '../../lib/busy'
import { Icon } from '../ui/Icon'
import { formatEpisode } from '../../lib/format'
import { posterToneStyle } from '../../lib/posterTones'
import type { ContinueItem } from '../../lib/endpoints'
import './continue-stage.css'

/** 继续观看最多几条（DESIGN.md「媒体库 ①」）：再多就成了第二个媒体库 */
export const MAX_CONTINUE = 3

interface Props {
  items: ContinueItem[]
  onPlay: (fileId: string) => void
  activeFileId: string | null
  pendingFileId: string | null
}

/**
 * 媒体库顶上的「继续观看」非对称影院舞台（Proposal A）：最多三条。
 * 1 条时为单张宽幅主卡；2–3 条时左侧为大图主卡（1.9fr），右侧竖排堆叠其余条目（1fr）。
 *
 * 优先显示作品横幅（banner，居中构图）；没有横幅或横幅加载失败时退回竖版海报（cover），
 * 按横向裁切并偏上（center 25%）避免切脸；两者都缺失时回退到无图版式。
 */
export function ContinueSection({ items, onPlay, activeFileId, pendingFileId }: Props) {
  if (items.length === 0) return null
  const visible = items.slice(0, MAX_CONTINUE)
  const [hero, ...rest] = visible
  return (
    <section className="cont" aria-labelledby="continue-heading">
      <h2 id="continue-heading" className="lib-section-title">继续观看</h2>
      <div className={rest.length === 0 ? 'cont-stage cont-stage--single' : 'cont-stage'}>
        <HeroCard
          key={hero.fileId}
          item={hero}
          onPlay={onPlay}
          isActive={hero.fileId === activeFileId}
          isPending={hero.fileId === pendingFileId}
        />
        {rest.length > 0 && (
          <div className="cont-stack">
            {rest.map((item) => (
              <SubCard
                key={item.fileId}
                item={item}
                onPlay={onPlay}
                isActive={item.fileId === activeFileId}
                isPending={item.fileId === pendingFileId}
              />
            ))}
          </div>
        )}
      </div>
    </section>
  )
}

interface CardProps {
  item: ContinueItem
  onPlay: (fileId: string) => void
  isActive: boolean
  isPending: boolean
}

/** 「第 02 集 · 还剩 14 分钟」：没有集号就只说还剩多久，时长未知就只说第几集 */
export function continueMeta(item: ContinueItem): string {
  const episode = item.episode !== null ? `第 ${formatEpisode(item.episode)} 集` : null
  const left = item.durationSec > 0 ? Math.max(1, Math.round((item.durationSec - item.positionSec) / 60)) : null
  return [episode, left !== null ? `还剩 ${left} 分钟` : null].filter(Boolean).join(' · ')
}

/** 主舞台卡片元信息：「第 02 集 · 分集标题 · 还剩 14 分钟」 */
function heroMeta(item: ContinueItem): string {
  const episode = item.episode !== null ? `第 ${formatEpisode(item.episode)} 集` : null
  const left = item.durationSec > 0 ? Math.max(1, Math.round((item.durationSec - item.positionSec) / 60)) : null
  return [episode, item.episodeTitle || null, left !== null ? `还剩 ${left} 分钟` : null].filter(Boolean).join(' · ')
}

function progressPct(item: ContinueItem): number {
  return item.durationSec > 0 ? Math.min(100, (item.positionSec / item.durationSec) * 100) : 0
}

function StageCover({ banner, cover, blankClassName }: { banner?: string; cover?: string; blankClassName: string }) {
  const [failedUrls, setFailedUrls] = useState<ReadonlySet<string>>(() => new Set())
  const markFailed = (url: string) => {
    setFailedUrls((prev) => {
      if (prev.has(url)) return prev
      const next = new Set(prev)
      next.add(url)
      return next
    })
  }
  if (banner && !failedUrls.has(banner)) {
    return <img src={banner} alt="" className="cont-art-banner" onError={() => markFailed(banner)} />
  }
  if (cover && !failedUrls.has(cover)) {
    return <img src={cover} alt="" onError={() => markFailed(cover)} />
  }
  return <span className={blankClassName} aria-hidden="true">流</span>
}

function HeroCard({ item, onPlay, isActive, isPending }: CardProps) {
  const pct = progressPct(item)
  const meta = heroMeta(item)
  return (
    <button
      type="button"
      className={isActive ? 'cont-hero cont-hero--active' : 'cont-hero'}
      style={posterToneStyle(item.posterTones)}
      {...inFlight(isPending, () => onPlay(item.fileId))}
    >
      <StageCover banner={item.banner} cover={item.cover} blankClassName="cont-hero-blank" />
      <span className="cont-hero-scrim" aria-hidden="true" />
      <span className="cont-hero-body">
        <span className="cont-hero-text">
          <span className="visually-hidden">继续播放 </span>
          <span className="cont-hero-title">{item.title}</span>
          {(meta || isActive) && (
            <span className="cont-hero-meta">
              {meta ? ` ${meta}` : null}
              {isActive && <span className="cont-stage-state">（正在播放）</span>}
            </span>
          )}
        </span>
        <span className="cont-hero-cta" aria-hidden="true">
          <Icon name="play" size={14} style={{ fill: 'currentColor', strokeWidth: 0 }} />
          {isActive ? '正在播放' : '继续播放'}
        </span>
      </span>
      <span className="cont-progress" aria-hidden="true">
        <span className="cont-progress-fill" style={{ width: `${pct}%` }} />
      </span>
    </button>
  )
}

function SubCard({ item, onPlay, isActive, isPending }: CardProps) {
  const pct = progressPct(item)
  const meta = continueMeta(item)
  return (
    <button
      type="button"
      className={isActive ? 'cont-sub cont-sub--active' : 'cont-sub'}
      style={posterToneStyle(item.posterTones)}
      {...inFlight(isPending, () => onPlay(item.fileId))}
    >
      <StageCover banner={item.banner} cover={item.cover} blankClassName="cont-sub-blank" />
      <span className="cont-sub-scrim" aria-hidden="true" />
      <span className="cont-sub-body">
        <span className="cont-sub-text">
          <span className="visually-hidden">继续播放 </span>
          <span className="cont-sub-title">{item.title}</span>
          {(meta || isActive) && (
            <span className="cont-sub-meta">
              {meta ? ` ${meta}` : null}
              {isActive && <span className="cont-stage-state">（正在播放）</span>}
            </span>
          )}
        </span>
        <span className="cont-sub-play" aria-hidden="true">
          <Icon name="play" size={13} style={{ fill: 'currentColor', strokeWidth: 0 }} />
        </span>
      </span>
      <span className="cont-progress" aria-hidden="true">
        <span className="cont-progress-fill" style={{ width: `${pct}%` }} />
      </span>
    </button>
  )
}
