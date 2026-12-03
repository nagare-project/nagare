import { useEffect, useId, useRef, type CSSProperties } from 'react'
import { useRailDrag, useRailMotion, useRailSlider } from '../home/useRail'
import type { FansubCell } from './magnetModel'
import s from './MagnetFansubStrip.module.css'

interface MagnetFansubStripProps {
  cells: readonly FansubCell[]
  selected: string | null
  /** 初始搜索尚未有结果时显示占位短横线。 */
  pending: boolean
  onPick: (key: string | null) => void
}

type StripVars = CSSProperties & Record<`--${string}`, string>

/**
 * 字幕组横条：固定宽度格子横排（「全部」+ 按发布数降序排列的各字幕组），
 * 复用首页横排的拖拽惯性与细滑块。
 */
export default function MagnetFansubStrip({ cells, selected, pending, onPick }: MagnetFansubStripProps) {
  const railId = useId()
  const railRef = useRef<HTMLDivElement | null>(null)
  const thumbRef = useRef<HTMLSpanElement | null>(null)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const motion = useRailMotion(railRef)
  const drag = useRailDrag({ onPress: motion.stop, onRelease: motion.fling })
  const slider = useRailSlider(
    railRef,
    { thumbRef, inputRef },
    motion,
    (first, last, total) => `第 ${first}–${last} 组，共 ${total} 个字幕组`,
  )
  const index = Math.max(
    0,
    cells.findIndex((cell) => cell.key === selected),
  )

  // 字幕组增减（列表到达、切换字幕筛选）不会改变 rail 自身宽度，主动通知滑块重新测量。
  useEffect(() => {
    railRef.current?.dispatchEvent(new Event('scroll'))
  }, [cells.length])

  // 清空筛选等操作把选中项切回「全部」时，确保当前指示项滚回可见区域。
  useEffect(() => {
    const current = railRef.current?.querySelector<HTMLElement>('[aria-pressed="true"]')
    current?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
  }, [index])

  const moving = drag.dragging || slider.dragging || motion.flinging
  const vars: StripVars = { '--cells': String(cells.length), '--at': String(index) }

  return (
    <div className={s.frame}>
      <div
        ref={railRef}
        id={railId}
        className={s.rail}
        style={vars}
        role="group"
        aria-label="字幕组"
        data-dragging={drag.dragging ? 'true' : undefined}
        data-moving={moving ? 'true' : undefined}
        {...drag.handlers}
      >
        {cells.map((cell) => {
          const name = cell.key === null ? '全部' : cell.key || '未署名'
          const count = pending ? '–' : String(cell.count)
          return (
            <button
              key={cell.key === null ? 'all' : `g:${cell.key}`}
              type="button"
              className={s.cell}
              data-card={cell.key === null ? undefined : ''}
              aria-pressed={cell.key === selected}
              title={name}
              onClick={() => onPick(cell.key)}
            >
              <b>{name}</b>
              <span aria-hidden="true">{count}</span>
              {!pending ? <span className={s.srOnly}> {cell.count} 条</span> : null}
            </button>
          )
        })}
      </div>
      <input
        ref={inputRef}
        type="range"
        className={s.scrub}
        aria-label="字幕组横条滚动"
        aria-controls={railId}
        min={0}
        step={1}
        defaultValue={0}
        disabled={!slider.overflow}
        hidden={!slider.overflow}
        {...slider.inputHandlers}
      />
      <div
        className={s.slider}
        data-overflow={slider.overflow ? 'true' : 'false'}
        data-active={slider.active ? 'true' : undefined}
        data-dragging={slider.dragging ? 'true' : undefined}
        aria-hidden
        {...slider.sliderHandlers}
      >
        <span className={s.track} />
        <span ref={thumbRef} className={s.thumb} />
      </div>
    </div>
  )
}
