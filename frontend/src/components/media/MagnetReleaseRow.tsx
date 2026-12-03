import { memo, useId } from 'react'
import { inFlight } from '../../lib/busy'
import type { SearchItem } from '../../lib/endpoints'
import { CheckIcon, CopyIcon, DownloadIcon, PlayIcon } from './magnetIcons'
import type { MagnetRow } from './magnetModel'
import s from './MagnetPanel.module.css'

export type CopyState = 'idle' | 'done' | 'failed'

export interface MagnetReleaseRowProps {
  row: MagnetRow
  index: number
  stagger: number
  badge: { text: string; isWord: boolean } | null
  subTag: string | null
  sourceName: string
  engineDown: boolean
  busy: boolean
  downloadState?: 'adding' | 'added'
  copyState: CopyState
  onPlay: (item: SearchItem, button: HTMLButtonElement) => void
  onDownload?: (item: SearchItem) => void
  onCopy?: (row: MagnetRow) => void
}

/**
 * 单条磁力发布卡片：字幕组/集号/日期 + 去前缀标题 + 标签元信息 + 播放/下载/复制操作。
 */
function MagnetReleaseRow({
  row,
  index,
  stagger,
  badge,
  subTag,
  sourceName,
  engineDown,
  busy,
  downloadState,
  copyState,
  onPlay,
  onDownload,
  onCopy,
}: MagnetReleaseRowProps) {
  const { resolution, codec, source } = row.facts
  const meta = [row.size, sourceName].filter(Boolean).join(' · ')
  const titleId = useId()
  const playLabel = row.isBatch || row.item.episode == null ? '选择文件' : '播放'
  const dlLabel = downloadState === 'adding' ? '加入中…' : downloadState === 'added' ? '已加入' : '下载'
  const copyTitle = copyState === 'done' ? '已复制' : copyState === 'failed' ? '复制失败' : '复制磁力'
  const hasMagnet = row.item.magnet.trim() !== ''

  return (
    <div className={s.row} role="listitem" data-row={index} style={{ animationDelay: `${stagger}ms` }}>
      <div className={s.rtop}>
        <span className={row.fansub ? s.fs : `${s.fs} ${s.fsNone}`}>{row.fansub || '未署名'}</span>
        {badge ? (
          <span className={badge.isWord ? `${s.epb} ${s.epbWord}` : s.epb}>{badge.text}</span>
        ) : null}
        {row.date ? <span className={s.date}>{row.date}</span> : null}
      </div>
      <p id={titleId} className={s.title}>
        {row.title}
      </p>
      <div className={s.rbot}>
        <div className={s.tags}>
          {resolution ? <span className={`${s.tag} ${s.tagRes}`}>{resolution}</span> : null}
          {subTag ? <span className={`${s.tag} ${s.tagSub}`}>{subTag}</span> : null}
          {codec ? <span className={s.tag}>{codec}</span> : null}
          {source ? <span className={s.tag}>{source}</span> : null}
          {meta ? <span className={s.meta}>{meta}</span> : null}
        </div>
        <div className={s.acts}>
          <button
            type="button"
            className={s.play}
            disabled={engineDown}
            title={busy ? '已有磁力任务，请先停止底部状态条中的任务' : undefined}
            aria-describedby={titleId}
            {...inFlight(busy, (event) => onPlay(row.item, event.currentTarget))}
          >
            <PlayIcon />
            {playLabel}
          </button>
          {onDownload ? (
            <button
              type="button"
              className={s.dlBtn}
              data-state={downloadState ?? 'idle'}
              title="整个种子完整下到下载目录，下完自动出现在媒体库里"
              aria-describedby={titleId}
              {...inFlight(downloadState !== undefined, () => onDownload(row.item))}
            >
              <DownloadIcon />
              {dlLabel}
            </button>
          ) : null}
          {hasMagnet && onCopy ? (
            <button
              type="button"
              className={s.copyBtn}
              data-state={copyState}
              aria-label="复制磁力"
              aria-describedby={titleId}
              title={copyTitle}
              onClick={() => onCopy(row)}
            >
              {copyState === 'done' ? <CheckIcon /> : <CopyIcon />}
            </button>
          ) : null}
        </div>
      </div>
    </div>
  )
}

export default memo(MagnetReleaseRow)
