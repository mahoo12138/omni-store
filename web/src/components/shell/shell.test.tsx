import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { Banner } from './Banner'
import { PageHeader } from './PageHeader'
import { ServiceStatus } from './ServiceStatus'
import { StateView } from './StateView'

// 这两个骨架件的契约是 e2e 的定位方式（getByRole('heading'|'status'|'alert')），
// 所以断言 markup 语义而不是样式类名。

describe('PageHeader', () => {
  it('renders the page title as the single h1 so getByRole(heading) still matches', () => {
    const html = renderToStaticMarkup(<PageHeader eyebrow="个人空间" title="收藏" description="说明" />)
    expect(html).toMatch(/<h1[^>]*>收藏<\/h1>/)
    expect(html).toContain('个人空间')
    expect(html).toContain('说明')
  })

  it('keeps actions out of the heading element', () => {
    const html = renderToStaticMarkup(
      <PageHeader title="文件管理" actions={<button type="button">新建</button>} />,
    )
    expect(html).toMatch(/<h1[^>]*>文件管理<\/h1>/)
    expect(html).toContain('新建')
  })

  it('keeps description before actions and renders titleAction beside the heading', () => {
    const html = renderToStaticMarkup(
      <PageHeader
        title="团队文件"
        description="用于测试读写权限和文件操作"
        titleAction={<button type="button">回收站</button>}
        actions={<button type="button">上传文件</button>}
      />,
    )
    expect(html).toMatch(/<h1[^>]*>团队文件<\/h1>/)
    expect(html.indexOf('回收站')).toBeGreaterThan(html.indexOf('团队文件'))
    expect(html.indexOf('用于测试读写权限和文件操作')).toBeLessThan(html.indexOf('上传文件'))
  })
})

describe('StateView', () => {
  it('marks error states as a live alert region', () => {
    const html = renderToStaticMarkup(<StateView kind="error" title="收藏加载失败" description="重试" />)
    expect(html).toContain('role="alert"')
    expect(html).toMatch(/<h2[^>]*>收藏加载失败<\/h2>/)
  })

  it('marks pending and loading as status regions with aria-busy', () => {
    for (const kind of ['pending', 'loading'] as const) {
      const html = renderToStaticMarkup(<StateView kind={kind} title="正在读取收藏…" />)
      expect(html).toContain('role="status"')
      expect(html).toContain('aria-busy="true"')
    }
  })

  it('does not put a live-region role on an empty state', () => {
    const html = renderToStaticMarkup(<StateView kind="empty" title="还没有收藏" />)
    expect(html).not.toContain('role="status"')
    expect(html).not.toContain('role="alert"')
    expect(html).toContain('还没有收藏')
  })

  it('treats filtered and unavailable as static states without a live region', () => {
    for (const kind of ['filtered', 'unavailable'] as const) {
      const html = renderToStaticMarkup(<StateView kind={kind} title="没有符合条件的记录" />)
      expect(html).not.toContain('role="status"')
      expect(html).not.toContain('role="alert"')
      expect(html).toContain('没有符合条件的记录')
    }
  })

  it('renders the plain layout without a heading or card chrome', () => {
    const html = renderToStaticMarkup(
      <StateView layout="plain" kind="empty" title="还没有用户" description="创建后即可登录" />,
    )
    expect(html).not.toContain('<h2')
    expect(html).toContain('还没有用户')
    expect(html).toContain('创建后即可登录')
  })

  it('keeps the plain pending state as a role=status live region', () => {
    const html = renderToStaticMarkup(<StateView layout="plain" kind="pending" title="正在加载…" />)
    expect(html).toContain('role="status"')
    expect(html).toContain('aria-busy="true"')
  })

  it('keeps the alert role on the wrapper because MessageBar itself is role=group', () => {
    const html = renderToStaticMarkup(<StateView kind="error" layout="inline" description="网络不可用" />)
    expect(html).toContain('role="alert"')
    expect(html).toContain('role="group"')
  })

  it('renders a branded page-level state with eyebrow, actions and a status signature', () => {
    const html = renderToStaticMarkup(
      <StateView
        kind="error"
        brand
        eyebrow="公开网盘 · 访问状态"
        titleAs={1}
        title="公开目录暂时不可用"
        description="无法连接到实例服务，请稍后重新加载。"
        action={<button type="button">重新加载</button>}
        status={{ tone: 'warning', label: '实例服务未响应', hint: '如持续出现，请联系实例管理员' }}
      />,
    )
    expect(html).toContain('role="alert"')
    expect(html).toMatch(/<h1[^>]*>公开目录暂时不可用<\/h1>/)
    expect(html).toContain('公开网盘 · 访问状态')
    expect(html).toContain('实例服务未响应')
    expect(html).toContain('如持续出现，请联系实例管理员')
    expect(html).toContain('重新加载')
  })

  it('keeps status dots decorative so the text carries the meaning', () => {
    const html = renderToStaticMarkup(
      <StateView kind="error" title="读取失败" status={{ tone: 'warning', label: '实例服务未响应' }} />,
    )
    expect(html).toMatch(/data-tone="warning"[^>]*aria-hidden="true"/)
  })

  it('renders custom artwork inside an aria-hidden stage and suppresses the default icon tile', () => {
    const html = renderToStaticMarkup(
      <StateView
        kind="empty"
        title="还没有收藏"
        icon={<span data-testid="fallback-icon" />}
        artwork={<svg data-testid="custom-art" aria-hidden="true" />}
        action={<button type="button">前往文件</button>}
        status={{ tone: 'neutral', label: '已收藏 0 项', hint: <nav aria-label="直达存储源" /> }}
      />,
    )
    expect(html).not.toContain('role="status"')
    expect(html).not.toContain('role="alert"')
    expect(html).not.toContain('fallback-icon')
    expect(html).toContain('data-testid="custom-art"')
    expect(html).toContain('已收藏 0 项')
    expect(html).toContain('aria-label="直达存储源"')
  })
})

describe('ServiceStatus', () => {
  it('keeps label and value as separate text nodes for exact queries', () => {
    const html = renderToStaticMarkup(<ServiceStatus label="新任务服务" value="状态未知" tone="neutral" />)
    expect(html).toContain('aria-live="polite"')
    expect(html).toContain('新任务服务')
    expect(html).toMatch(/<span[^>]*>状态未知<\/span>/)
    expect(html).toContain('data-tone="neutral"')
  })
})

describe('Banner', () => {  it('gives error and warning banners the alert role and info/success the status role', () => {
    expect(renderToStaticMarkup(<Banner intent="error">失败</Banner>)).toContain('role="alert"')
    expect(renderToStaticMarkup(<Banner intent="warning">冲突</Banner>)).toContain('role="alert"')
    expect(renderToStaticMarkup(<Banner intent="info">已进入只读</Banner>)).toContain('role="status"')
    expect(renderToStaticMarkup(<Banner intent="success">已保存</Banner>)).toContain('role="status"')
  })

  it('renders the message text inside the native MessageBar group', () => {
    const html = renderToStaticMarkup(<Banner intent="error">文件列表加载失败</Banner>)
    expect(html).toContain('role="group"')
    expect(html).toContain('文件列表加载失败')
  })

  it('defaults to info and keeps title and action reachable', () => {
    const html = renderToStaticMarkup(
      <Banner title="读取失败" action={<button type="button">重试</button>}>明细</Banner>,
    )
    expect(html).toContain('role="status"')
    expect(html).toContain('读取失败')
    expect(html).toContain('重试')
    expect(html).toContain('明细')
  })
})
