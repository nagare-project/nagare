import type { MouseEvent } from 'react'
import { useRouter } from '@tanstack/react-router'
import { Icon } from '../ui/Icon'
import { useNavBackTarget } from './NavHistoryContext'
import '../../styles/panels.css'

export interface PageBackProps {
  /** 直接打开当前页（无站内上一页）时退回的站内地址 */
  fallbackTo: string
  /** 直接打开当前页时显示的短标签；缺省为「返回」 */
  fallbackLabel?: string
  /** page：深色子页蓝字（3A）；hero：作品页横幅图上的白字 + 软阴影（3A） */
  variant?: 'page' | 'hero'
}

/** 提取路径部分（去掉 ?search 与 #hash），用于判断上一页是否就是回退父页 */
function stripQueryAndHash(href: string): string {
  const cut = href.search(/[?#]/)
  return cut === -1 ? href : href.slice(0, cut)
}

/**
 * 子页统一的 iOS 3A 返回链接：
 * - 有站内上一页时显示上一页中文短名，普通左键点击弹出路由历史；
 * - 直达或刷新打开（无站内上一页）时显示 fallbackLabel（默认「返回」），点击导航至 fallbackTo；
 * - 渲染真实 <a href>，右键/中键/修饰键新标签页打开与无路由上下文的组件测试均可正常工作。
 */
export function PageBack({ fallbackTo, fallbackLabel, variant = 'page' }: PageBackProps) {
  const router = useRouter({ warn: false })
  const backTarget = useNavBackTarget()
  const fallbackPath = stripQueryAndHash(fallbackTo)

  const href = backTarget !== null ? backTarget.href : fallbackTo
  const label =
    backTarget !== null
      ? fallbackLabel !== undefined &&
        fallbackLabel !== '返回' &&
        backTarget.pathname === fallbackPath
        ? fallbackLabel
        : backTarget.label
      : (fallbackLabel ?? '返回')

  function handleClick(event: MouseEvent<HTMLAnchorElement>): void {
    if (!router || event.defaultPrevented || event.button !== 0) return
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    if (backTarget !== null) {
      if (backTarget.delta === -1) {
        router.history.back()
      } else {
        router.history.go(backTarget.delta)
      }
      return
    }
    void router.navigate({ href: fallbackTo })
  }

  return (
    <a
      href={href}
      className={variant === 'hero' ? 'work-hero-back' : 'page-back'}
      onClick={handleClick}
    >
      <Icon name="left" size={20} strokeWidth={2.3} />
      <span className="page-back-label">{label}</span>
    </a>
  )
}
