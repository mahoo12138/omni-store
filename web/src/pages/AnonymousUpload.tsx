import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Image, mergeClasses } from '@fluentui/react-components'
import { ApiRequestError } from '../api/client'
import { fetchAnonymousStatus, uploadAnonymousImage } from '../api/imagebed'
import { PublicFrame } from '../components/shell/PublicFrame'
import { PageHeader } from '../components/shell/PageHeader'
import { ServiceStatus } from '../components/shell/ServiceStatus'
import { StateView } from '../components/shell/StateView'
import { Button } from '../components/ui/Button'
import {
  IconCheck,
  IconCopy,
  IconExternalLink,
  IconImage,
  IconUpload,
} from '../components/ui/Icon'
import { Banner } from '../components/shell/Banner'
import { Tooltip } from '../components/ui/Tooltip'
import { useStyles } from './AnonymousUpload.styles'

const ACCEPTED_TYPES = new Set(['image/jpeg', 'image/png', 'image/webp', 'image/gif'])
const MAX_CONCURRENT_UPLOADS = 3

type UploadState = 'queued' | 'uploading' | 'success' | 'error'
type LinkFormat = 'direct' | 'markdown' | 'html' | 'bbcode'

interface UploadItem {
  id: string
  file: File
  previewUrl: string
  state: UploadState
  url?: string
  expiresAt?: string | null
  error?: string
}

interface LinkOption {
  key: LinkFormat
  label: string
  value: string
}

function createUploadId(file: File, index: number) {
  const randomPart = typeof crypto.randomUUID === 'function'
    ? crypto.randomUUID()
    : Math.random().toString(36).slice(2)
  return `${randomPart}-${index}-${file.name}-${file.lastModified}`
}

function formatFileSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / 1024 / 1024).toFixed(2)} MB`
}

function formatExpiryDate(value: string) {
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return `${date.toLocaleDateString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit' })} 失效`
}

function cleanAltText(filename: string) {
  return filename.replace(/[\[\]<>"']/g, '').trim() || 'image'
}

function getLinkOptions(item: UploadItem): LinkOption[] {
  if (!item.url) return []
  const alt = cleanAltText(item.file.name)
  return [
    { key: 'direct', label: '直链', value: item.url },
    { key: 'markdown', label: 'Markdown', value: `![${alt}](${item.url})` },
    { key: 'html', label: 'HTML', value: `<img src="${item.url}" alt="${alt}" />` },
    { key: 'bbcode', label: 'BBCode', value: `[img]${item.url}[/img]` },
  ]
}

async function writeClipboard(value: string) {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(value)
    return
  }

  const textarea = document.createElement('textarea')
  textarea.value = value
  textarea.style.position = 'fixed'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  const copied = document.execCommand('copy')
  textarea.remove()
  if (!copied) throw new Error('copy failed')
}

function ResultLinks({
  item,
  copiedKey,
  onCopy,
}: {
  item: UploadItem
  copiedKey: string
  onCopy: (value: string, key: string, label: string) => void
}) {
  const css = useStyles()
  return (
    <div className={css.linkGrid}>
      {getLinkOptions(item).map((option) => {
        const key = `${item.id}-${option.key}`
        const copied = copiedKey === key
        return (
          <div className={css.linkField} key={option.key}>
            <label className={css.linkLabel} htmlFor={key}>{option.label}</label>
            <div className={css.linkControl}>
              <input
                id={key}
                className={css.linkInput}
                value={option.value}
                readOnly
                spellCheck={false}
                autoComplete="off"
                onFocus={(event) => event.currentTarget.select()}
              />
              <button
                type="button"
                className={mergeClasses(css.linkCopyButton, copied && css.linkCopyButtonCopied)}
                onClick={() => onCopy(option.value, key, option.label)}
                aria-label={`复制${option.label}`}
              >
                <span className={css.inlineIcon} aria-hidden="true">
                  {copied ? <IconCheck size={14} /> : <IconCopy size={14} />}
                </span>
                <span>{copied ? '已复制' : '复制'}</span>
              </button>
            </div>
          </div>
        )
      })}
    </div>
  )
}

function UploadResult({
  item,
  copiedKey,
  onCopy,
}: {
  item: UploadItem
  copiedKey: string
  onCopy: (value: string, key: string, label: string) => void
}) {
  const css = useStyles()
  const isPending = item.state === 'queued' || item.state === 'uploading'
  const expiryText = item.expiresAt ? formatExpiryDate(item.expiresAt) : ''

  return (
    <article className={css.resultItem} aria-busy={isPending}>
      <div className={css.resultSummary}>
        {item.previewUrl ? (
          <div className={css.previewFrame}>
            <Image className={css.preview} fit="cover" src={item.previewUrl} alt={`${item.file.name} 预览`} />
          </div>
        ) : (
          <span className={css.previewPlaceholder} aria-hidden="true"><IconImage size={22} /></span>
        )}
        <div className={css.fileMeta}>
          <h3 className={mergeClasses(css.fileName, 'omnistore-clamp-2')} title={item.file.name}>{item.file.name}</h3>
          <div className={css.fileMetaRow}>
            <span className={css.fileSize}>{formatFileSize(item.file.size)}</span>
            {isPending && (
              <span className={css.statusUploading}>
                <span className={css.spinner} aria-hidden="true" />
                <span>{item.state === 'queued' ? '等待上传' : '正在上传'}</span>
              </span>
            )}
            {item.state === 'success' && (
              <span className={css.statusSuccess}>
                <span className={css.inlineIcon} aria-hidden="true"><IconCheck size={14} /></span>
                <span>上传完成</span>
              </span>
            )}
            {item.state === 'success' && expiryText && (
              <span className={css.fileExpiry}>{expiryText}</span>
            )}
            {item.state === 'error' && <span className={css.statusError}>{item.error}</span>}
          </div>
        </div>
        {item.url && (
          <Tooltip content="查看图片">
            <a
              className={css.previewLink}
              href={item.url}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={`在新窗口查看 ${item.file.name}`}
            >
              <span className={css.previewLinkLabel}>查看图片</span>
              <span className={css.inlineIcon} aria-hidden="true"><IconExternalLink size={15} /></span>
            </a>
          </Tooltip>
        )}
      </div>
      {isPending && (
        <div className={css.progressTrack} role="progressbar" aria-label={`正在上传 ${item.file.name}`}>
          <span className={css.progressBar} />
        </div>
      )}
      {item.state === 'success' && <ResultLinks item={item} copiedKey={copiedKey} onCopy={onCopy} />}
    </article>
  )
}

export function AnonymousUploadPage() {
  const css = useStyles()
  const status = useQuery({
    queryKey: ['anon-status'],
    queryFn: fetchAnonymousStatus,
    retry: false,
  })
  const fileInputRef = useRef<HTMLInputElement>(null)
  const previewUrlsRef = useRef(new Set<string>())
  const copyTimerRef = useRef<number | undefined>(undefined)
  const uploadQueueRef = useRef<UploadItem[]>([])
  const activeUploadCountRef = useRef(0)
  const [items, setItems] = useState<UploadItem[]>([])
  const [dragActive, setDragActive] = useState(false)
  const [copiedKey, setCopiedKey] = useState('')
  const [copiedAnnouncement, setCopiedAnnouncement] = useState('')
  const [copyError, setCopyError] = useState('')

  const enabled = status.data?.enabled === true
  const maxBytes = (status.data?.max_file_size_mb ?? 0) * 1024 * 1024
  const successItems = useMemo(() => items.filter((item) => item.state === 'success'), [items])
  const isUploading = items.some((item) => item.state === 'queued' || item.state === 'uploading')

  const updateItem = useCallback((id: string, patch: Partial<UploadItem>) => {
    setItems((current) => current.map((item) => (item.id === id ? { ...item, ...patch } : item)))
  }, [])

  const pumpUploadQueue = useCallback(function pump() {
    while (activeUploadCountRef.current < MAX_CONCURRENT_UPLOADS && uploadQueueRef.current.length > 0) {
      const item = uploadQueueRef.current.shift()
      if (!item) return
      activeUploadCountRef.current += 1
      updateItem(item.id, { state: 'uploading' })
      void uploadAnonymousImage(item.file)
        .then((response) => updateItem(item.id, { state: 'success', url: response.url, expiresAt: response.expires_at }))
        .catch((error) => {
          updateItem(item.id, {
            state: 'error',
            error: error instanceof ApiRequestError ? error.message : '上传失败，请稍后重试',
          })
        })
        .finally(() => {
          activeUploadCountRef.current -= 1
          pump()
        })
    }
  }, [updateItem])

  const addFiles = useCallback(
    (files: File[]) => {
      if (!enabled || files.length === 0) return

      const nextItems = files.map<UploadItem>((file, index) => {
        const previewUrl = file.type.startsWith('image/') ? URL.createObjectURL(file) : ''
        if (previewUrl) previewUrlsRef.current.add(previewUrl)
        let error = ''
        if (!ACCEPTED_TYPES.has(file.type)) {
          error = '仅支持 JPG、PNG、WebP 或 GIF 图片'
        } else if (file.size > maxBytes) {
          error = `图片超过 ${status.data?.max_file_size_mb} MB 上限`
        }
        return {
          id: createUploadId(file, index),
          file,
          previewUrl,
          state: error ? 'error' : 'queued',
          error: error || undefined,
        }
      })

      setItems((current) => [...nextItems, ...current])
      const validItems = nextItems.filter((item) => item.state === 'queued')
      if (validItems.length > 0) {
        uploadQueueRef.current.push(...validItems)
        pumpUploadQueue()
      }
    },
    [enabled, maxBytes, pumpUploadQueue, status.data?.max_file_size_mb],
  )

  useEffect(() => {
    function handleDocumentPaste(event: globalThis.ClipboardEvent) {
      const target = event.target
      if (target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement) return
      const files = Array.from(event.clipboardData?.files ?? []).filter((file) => file.type.startsWith('image/'))
      if (files.length > 0) {
        event.preventDefault()
        addFiles(files)
      }
    }
    document.addEventListener('paste', handleDocumentPaste)
    return () => document.removeEventListener('paste', handleDocumentPaste)
  }, [addFiles])

  useEffect(() => {
    return () => {
      previewUrlsRef.current.forEach((url) => URL.revokeObjectURL(url))
      if (copyTimerRef.current) window.clearTimeout(copyTimerRef.current)
    }
  }, [])

  function handleDrop(event: DragEvent<HTMLButtonElement>) {
    event.preventDefault()
    setDragActive(false)
    addFiles(Array.from(event.dataTransfer.files))
  }

  async function copyValue(value: string, key: string, label: string) {
    setCopyError('')
    try {
      await writeClipboard(value)
      setCopiedKey(key)
      setCopiedAnnouncement(`已复制${label}`)
      if (copyTimerRef.current) window.clearTimeout(copyTimerRef.current)
      copyTimerRef.current = window.setTimeout(() => {
        setCopiedKey('')
        setCopiedAnnouncement('')
      }, 1800)
    } catch {
      setCopyError('无法访问剪贴板，请选中链接后手动复制')
    }
  }

  function copyAllDirectLinks() {
    const value = successItems.map((item) => item.url).filter(Boolean).join('\n')
    if (value) void copyValue(value, 'all-direct', '全部直链')
  }

  const hasItems = items.length > 0

  return (
    <PublicFrame>
      <section className={css.page}>
        <PageHeader
          eyebrow="公开匿名图片托管"
          title="匿名图床"
          actions={
            status.isPending ? null : (
              <ServiceStatus
                label="上传服务"
                tone={status.isError ? 'warning' : enabled ? 'success' : 'neutral'}
                value={status.isError ? '状态未知' : enabled ? '可以使用' : '暂未开放'}
              />
            )
          }
        />

        <div className={css.workbenchStage}>
          {status.isPending && (
            <div className={css.workbench} aria-label="正在读取上传服务状态" aria-busy="true">
              <div className={css.loadingState}>
                <span className={css.loadingLineWide} />
                <span className={css.loadingLine} />
              </div>
            </div>
          )}

          {status.isError && (
            <StateView
              kind="error"
              brand
              eyebrow="匿名图床 · 上传服务"
              title="暂时无法读取上传服务"
              description="无法连接到实例服务，请稍后重新检查。"
              action={<Button onClick={() => status.refetch()}>重新检查</Button>}
              status={{
                tone: 'warning',
                label: '上传服务未响应',
                hint: '如持续出现，请联系实例管理员',
              }}
            />
          )}

          {status.isSuccess && !enabled && (
            <StateView
              kind="unavailable"
              brand
              eyebrow="匿名图床 · 上传服务"
              title="匿名上传暂未开放"
              description="此实例暂未开放匿名图床。"
              status={{
                tone: 'neutral',
                label: '此实例未开放匿名上传',
              }}
            />
          )}

          {status.isSuccess && enabled && (
            <div className={css.workbench}>
              <input
                ref={fileInputRef}
                className={css.visuallyHidden}
                type="file"
                accept="image/jpeg,image/png,image/webp,image/gif"
                multiple
                onChange={(event) => {
                  addFiles(Array.from(event.currentTarget.files ?? []))
                  event.currentTarget.value = ''
                }}
              />
              <div className={mergeClasses(css.dropZoneWrap, hasItems && css.dropZoneWrapCompact)}>
                <button
                  type="button"
                  className={mergeClasses(
                    css.dropZone,
                    hasItems && css.dropZoneCompact,
                    dragActive && css.dropZoneActive,
                  )}
                  aria-label="选择或拖入要上传的图片"
                  onClick={() => fileInputRef.current?.click()}
                  onDragEnter={(event) => {
                    event.preventDefault()
                    setDragActive(true)
                  }}
                  onDragOver={(event) => event.preventDefault()}
                  onDragLeave={(event) => {
                    if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setDragActive(false)
                  }}
                  onDrop={handleDrop}
                >
                  <span className={mergeClasses(css.dropCorner, css.dropCornerTL)} data-drop-corner="" aria-hidden="true" />
                  <span className={mergeClasses(css.dropCorner, css.dropCornerTR)} data-drop-corner="" aria-hidden="true" />
                  <span className={mergeClasses(css.dropCorner, css.dropCornerBL)} data-drop-corner="" aria-hidden="true" />
                  <span className={mergeClasses(css.dropCorner, css.dropCornerBR)} data-drop-corner="" aria-hidden="true" />
                  <span className={css.dropAction}>
                    <span className={css.uploadIcon} data-drop-icon="" aria-hidden="true"><IconUpload size={22} /></span>
                    <span className={css.dropCopy}>
                      <strong className={css.dropTitle}>{dragActive ? '松开即可上传' : '拖拽图片，或点击选择'}</strong>
                      <span className={css.dropHint}>也可以在页面任意位置粘贴剪贴板图片</span>
                    </span>
                  </span>
                  <span className={css.dropMeta}>
                    <span className={mergeClasses(css.dropMetaItem, css.dropMetaMono)}>JPG / PNG / WebP / GIF</span>
                    <span className={css.dropMetaItem}>单张最大 {status.data.max_file_size_mb} MB</span>
                    <span className={css.dropMetaItem}>最多 3 张并行处理</span>
                    {status.data.anonymous_retention_days > 0 && (
                      <span className={css.dropMetaItem}>上传后 {status.data.anonymous_retention_days} 天失效</span>
                    )}
                  </span>
                </button>
              </div>

              {hasItems && (
                <div className={css.results}>
                  <div className={css.resultsHeader}>
                    <div className={css.resultsHeadingGroup}>
                      <h2 className={css.resultsTitle}>本次上传</h2>
                      <p className={css.resultsCount}>
                        {isUploading ? '正在上传…' : `已处理 ${items.length} 张图片`}
                      </p>
                    </div>
                    <div className={css.resultActions}>
                      <Button variant="secondary" icon={<IconUpload size={16} />} onClick={() => fileInputRef.current?.click()}>
                        继续上传
                      </Button>
                      <Button
                        disabled={successItems.length === 0}
                        onClick={copyAllDirectLinks}
                        icon={copiedKey === 'all-direct' ? <IconCheck size={16} /> : <IconCopy size={16} />}
                      >{copiedKey === 'all-direct' ? '已复制全部直链' : '复制全部直链'}</Button>
                    </div>
                  </div>
                  {copyError && <Banner intent="error" className={css.bannerInset}>{copyError}</Banner>}
                  <div className={css.resultList}>
                    {items.map((item) => (
                      <UploadResult key={item.id} item={item} copiedKey={copiedKey} onCopy={copyValue} />
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </div>

        <p className={css.privacyNote}>无需登录 · 不保留上传历史 · 请自行保存需要的链接</p>
        <div className={css.srStatus} aria-live="polite">{copiedAnnouncement}</div>
      </section>
    </PublicFrame>
  )
}
