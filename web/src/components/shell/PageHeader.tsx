import type { ReactNode } from 'react'
import { Body1, Caption1Strong, Title1, Title3, mergeClasses } from '@fluentui/react-components'
import { useShellStyles } from './shell.styles'

// 页头：eyebrow + (h1 标题 [+ 行内辅助动作] + 说明) + 右侧动作区。
// 标题与说明收在同一个左侧块里，窄屏折行时说明始终紧跟标题，不会被按钮区插到中间。
// 标题用 Title1（= fontSizeHero800 32px），移动端收至 28px，与既有页面标题节奏一致。
export function PageHeader({
  eyebrow,
  title,
  titleId,
  description,
  titleAction,
  actions,
  children,
  className,
  size = 'default',
}: {
  eyebrow?: ReactNode
  title: ReactNode
  titleId?: string
  description?: ReactNode
  /** 始终与 h1 同行右对齐的轻操作（例如移动端的回收站入口）。 */
  titleAction?: ReactNode
  actions?: ReactNode
  children?: ReactNode
  className?: string
  /** compact：h1 用 Title3(24px) 且与内容的间距收到 24px，用于设置类页面。 */
  size?: 'default' | 'compact'
}) {
  const css = useShellStyles()
  return (
    <header
      className={mergeClasses(css.pageHeader, className ?? '')}
      data-compact={size === 'compact' ? '' : undefined}
    >
      {eyebrow ? (
        <Caption1Strong as="p" className={css.pageEyebrow}>
          {eyebrow}
        </Caption1Strong>
      ) : null}
      <div className={css.pageHeadline}>
        <div className={css.pageHeading}>
          <div className={css.pageTitleRow}>
            {size === 'compact' ? (
              <Title3 as="h1" id={titleId} className={css.pageTitle}>{title}</Title3>
            ) : (
              <Title1 as="h1" id={titleId} className={mergeClasses(css.pageTitle, css.pageTitleDefault)}>{title}</Title1>
            )}
            {titleAction ? <div className={css.pageTitleAction}>{titleAction}</div> : null}
          </div>
          {description ? (
            <Body1 as="p" className={css.pageDescription}>
              {description}
            </Body1>
          ) : null}
        </div>
        {actions ? <div className={css.pageActions}>{actions}</div> : null}
      </div>
      {children}
    </header>
  )
}
