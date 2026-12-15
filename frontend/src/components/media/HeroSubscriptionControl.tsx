import { useEffect, useRef, useState } from 'react'
import { inFlight } from '../../lib/busy'
import { errorText } from '../../lib/format'
import { COLLECTION_LABELS, entryStatus } from '../../lib/media'
import type { CollectionEdit, CollectionStatus } from '../../lib/media'
import { useCollection } from './CollectionContext'
import type { MediaSummary } from './types'
import './hero-subscription.css'

const STATUS_VALUES: readonly CollectionStatus[] = ['watching', 'completed', 'plan_to_watch', 'dropped']
const SCORE_VALUES = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10] as const

/**
 * 作品详情页 Hero 的内联追番控件（对齐 animego SubscriptionButton）：
 *   - 未追番：单颗玻璃按钮「+ 添加到列表」，点击直接加入「在看」
 *   - 已追番：原地展开「状态下拉 | 已看 N/M + 细进度条」、「★ 评分 / ★ N/10」、「移除」
 */
export function HeroSubscriptionControl({ media }: { media: MediaSummary }) {
  const collection = useCollection()
  const entry = collection.entries.find((e) => e.anilistId === media.id)
  const [pending, setPending] = useState(false)
  const [scoreOpen, setScoreOpen] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const busy = useRef(false)
  const scoreWrapRef = useRef<HTMLDivElement>(null)
  const scoreBtnRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    if (!scoreOpen) return
    const onPointerDown = (event: PointerEvent) => {
      if (scoreWrapRef.current && !scoreWrapRef.current.contains(event.target as Node)) {
        setScoreOpen(false)
      }
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setScoreOpen(false)
        scoreBtnRef.current?.focus()
      }
    }
    document.addEventListener('pointerdown', onPointerDown)
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('pointerdown', onPointerDown)
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [scoreOpen])

  if (!collection.loggedIn) return null

  async function runSave(edit: CollectionEdit) {
    if (busy.current) return
    busy.current = true
    setPending(true)
    setError(null)
    try {
      await collection.save(media.id, edit)
    } catch (err) {
      setError(errorText(err, '保存收藏失败，请重试'))
    } finally {
      busy.current = false
      setPending(false)
    }
  }

  async function runRemove() {
    if (busy.current) return
    busy.current = true
    setPending(true)
    setError(null)
    setScoreOpen(false)
    try {
      await collection.remove(media.id)
    } catch (err) {
      setError(errorText(err, '移除收藏失败，请重试'))
    } finally {
      busy.current = false
      setPending(false)
    }
  }

  if (!entry) {
    return (
      <div className="hero-sub">
        <button
          type="button"
          className="hero-btn hero-btn--heavy"
          {...inFlight(pending, () => void runSave({ status: 'watching', progress: 0, score: null }))}
        >
          + 添加到列表
        </button>
        {error !== null && <p className="hero-sub-error" role="alert">{error}</p>}
      </div>
    )
  }

  const currentStatus = entryStatus(entry)
  const currentProgress = entry.currentEpisode ?? 0
  const currentScore = entry.score ?? null
  const totalEpisodes = media.episodes
  const pct = totalEpisodes && totalEpisodes > 0 ? Math.min(100, (currentProgress / totalEpisodes) * 100) : 0

  function handleStatusChange(nextStatus: CollectionStatus) {
    const nextProgress = nextStatus === 'completed' && totalEpisodes ? totalEpisodes : currentProgress
    void runSave({ status: nextStatus, progress: nextProgress, score: currentScore })
  }

  function handleScoreSelect(n: number) {
    setScoreOpen(false)
    const nextScore = currentScore === n ? null : n
    void runSave({ status: currentStatus, progress: currentProgress, score: nextScore })
  }

  return (
    <div className="hero-sub">
      <div className="hero-sub-group">
        <select
          className="hero-sub-select"
          aria-label="观看状态"
          value={currentStatus}
          onChange={(event) => handleStatusChange(event.target.value as CollectionStatus)}
        >
          {STATUS_VALUES.map((status) => (
            <option key={status} value={status}>
              {COLLECTION_LABELS[status]}
            </option>
          ))}
        </select>

        {totalEpisodes !== null && totalEpisodes > 0 && (
          <>
            <span className="hero-sub-sep" aria-hidden="true" />
            <span className="hero-sub-progress">
              已看
              <span className="hero-sub-count">{currentProgress}</span>
              <span className="hero-sub-denom">/{totalEpisodes}</span>
              <span className="hero-sub-bar" aria-hidden="true">
                <span className="hero-sub-fill" style={{ width: `${pct}%` }} />
              </span>
            </span>
          </>
        )}
      </div>

      <div ref={scoreWrapRef} className="hero-sub-score-wrap">
        <button
          ref={scoreBtnRef}
          type="button"
          className={currentScore !== null ? 'hero-sub-score-btn hero-sub-score-btn--rated' : 'hero-sub-score-btn'}
          aria-haspopup="true"
          aria-expanded={scoreOpen}
          {...inFlight(pending, () => setScoreOpen((open) => !open))}
        >
          {currentScore !== null ? `★ ${currentScore}/10` : '★ 评分'}
        </button>

        {scoreOpen && (
          <div className="hero-sub-score-popup" role="group" aria-label="选择评分">
            {SCORE_VALUES.map((n) => {
              const cls =
                n === currentScore
                  ? 'hero-sub-score-num hero-sub-score-num--active'
                  : currentScore !== null && n < currentScore
                    ? 'hero-sub-score-num hero-sub-score-num--below'
                    : 'hero-sub-score-num'
              return (
                <button
                  key={n}
                  type="button"
                  className={cls}
                  aria-pressed={n === currentScore}
                  {...inFlight(pending, () => handleScoreSelect(n))}
                >
                  {n}
                </button>
              )
            })}
          </div>
        )}
      </div>

      <button
        type="button"
        className="hero-sub-remove"
        {...inFlight(pending, () => void runRemove())}
      >
        移除
      </button>

      {error !== null && <p className="hero-sub-error" role="alert">{error}</p>}
    </div>
  )
}
