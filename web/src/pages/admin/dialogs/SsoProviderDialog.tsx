import { useEffect, useId, useMemo, useState, type FormEvent } from 'react'
import { Checkbox, Input } from '@fluentui/react-components'
import { useMutation } from '@tanstack/react-query'
import { ApiRequestError } from '../../../api/client'
import {
  adminCreateSsoProvider,
  adminTestSsoProvider,
  adminUpdateSsoProvider,
  getSsoTemplatePreset,
  SSO_TEMPLATES,
  type SsoProbeResult,
  type SsoProvider,
  type SsoProviderInput,
  type SsoProviderType,
  type SsoTemplateId,
} from '../../../api/sso'
import { Banner } from '../../../components/shell/Banner'
import { FormField, FormLayout } from '../../../components/shell/FormLayout'
import { Button } from '../../../components/ui/Button'
import { DialogWrap } from '../../../components/ui/Dialog'
import { IconCopy, IconPlug } from '../../../components/ui/Icon'
import { Select } from '../../../components/ui/Select'
import { Tabs } from '../../../components/ui/Tabs'
import { toastError, toastSuccess } from '../../../components/ui/Toast'
import { useStyles } from '../sections/sso.styles'

type DialogTab = 'connection' | 'mapping'

const PROVIDER_ID_RE = /^[a-z0-9][a-z0-9-]{0,31}$/

function scopesToText(scopes: string[] | undefined): string {
  return (scopes ?? []).join(' ')
}

function textToScopes(text: string): string[] {
  return text.split(/[\s,]+/).map((item) => item.trim()).filter(Boolean)
}

interface FormDraft {
  id: string
  name: string
  type: SsoProviderType
  template: SsoTemplateId
  enabled: boolean
  issuer: string
  clientId: string
  clientSecret: string
  authUrl: string
  tokenUrl: string
  userInfoUrl: string
  scopesText: string
  identifierField: string
  displayNameField: string
  emailField: string
  avatarField: string
  identifierFilter: string
  autoLinkUsername: boolean
  autoCreateUsers: boolean
}

function createDraftFromPreset(template: SsoTemplateId, typeOverride?: SsoProviderType): FormDraft {
  const preset = getSsoTemplatePreset(template)
  const type = typeOverride ?? preset.defaultType
  const defaults = type === 'oidc' ? preset.oidc : preset.oauth2
  return {
    id: preset.suggestedId,
    name: preset.suggestedName,
    type,
    template: preset.id,
    enabled: true,
    issuer: preset.oidc.issuer,
    clientId: '',
    clientSecret: '',
    authUrl: preset.oauth2.authUrl,
    tokenUrl: preset.oauth2.tokenUrl,
    userInfoUrl: preset.oauth2.userInfoUrl,
    scopesText: scopesToText(defaults.scopes),
    identifierField: defaults.identifierField,
    displayNameField: defaults.displayNameField,
    emailField: defaults.emailField,
    avatarField: defaults.avatarField,
    identifierFilter: '',
    autoLinkUsername: false,
    autoCreateUsers: false,
  }
}

function createDraftFromProvider(p: SsoProvider): FormDraft {
  return {
    id: p.id,
    name: p.name,
    type: p.type,
    template: p.template,
    enabled: p.enabled,
    issuer: p.issuer,
    clientId: p.client_id,
    clientSecret: '',
    authUrl: p.auth_url,
    tokenUrl: p.token_url,
    userInfoUrl: p.user_info_url,
    scopesText: scopesToText(p.scopes),
    identifierField: p.identifier_field,
    displayNameField: p.display_name_field,
    emailField: p.email_field,
    avatarField: p.avatar_field,
    identifierFilter: p.identifier_filter,
    autoLinkUsername: p.auto_link_username,
    autoCreateUsers: p.auto_create_users,
  }
}

export function SsoProviderDialog({
  open,
  provider,
  publicUrl,
  onOpenChange,
  onSaved,
}: {
  open: boolean
  provider: SsoProvider | null
  publicUrl: string
  onOpenChange: (open: boolean) => void
  onSaved: (saved: SsoProvider, isEdit: boolean) => void
}) {
  const css = useStyles()
  const formId = useId()
  const isEdit = provider !== null

  const [tab, setTab] = useState<DialogTab>('connection')
  const [draft, setDraft] = useState<FormDraft>(() =>
    provider ? createDraftFromProvider(provider) : createDraftFromPreset('casdoor'),
  )
  const [error, setError] = useState('')
  const [probe, setProbe] = useState<SsoProbeResult | null>(null)
  const [probing, setProbing] = useState(false)

  useEffect(() => {
    if (!open) return
    setTab('connection')
    setDraft(provider ? createDraftFromProvider(provider) : createDraftFromPreset('casdoor'))
    setError('')
    setProbe(null)
    setProbing(false)
  }, [open, provider])

  const preset = useMemo(() => getSsoTemplatePreset(draft.template), [draft.template])

  const regexError = useMemo(() => {
    const raw = draft.identifierFilter.trim()
    if (!raw) return ''
    try {
      new RegExp(raw)
      return ''
    } catch {
      return '正则表达式语法无效，请检查括号或转义字符。'
    }
  }, [draft.identifierFilter])

  const callbackUrl = useMemo(() => {
    const base = (publicUrl || window.location.origin).replace(/\/+$/, '')
    const slug = draft.id.trim() || '<提供商ID>'
    return `${base}/api/v1/auth/sso/${slug}/callback`
  }, [publicUrl, draft.id])

  const hasCustomPolicy = Boolean(
    draft.identifierFilter.trim() || draft.autoLinkUsername || draft.autoCreateUsers,
  )

  const saveMutation = useMutation({
    mutationFn: (payload: SsoProviderInput) =>
      isEdit && provider
        ? adminUpdateSsoProvider(provider.id, payload)
        : adminCreateSsoProvider(payload),
    onSuccess: (saved) => {
      onSaved(saved, isEdit)
    },
    onError: (err) => {
      setError(err instanceof ApiRequestError ? err.message : '保存失败，请重试。')
    },
  })

  function updateField<K extends keyof FormDraft>(key: K, value: FormDraft[K]) {
    setDraft((prev) => ({ ...prev, [key]: value }))
  }

  function handleTemplateChange(nextTemplate: SsoTemplateId) {
    const nextPreset = getSsoTemplatePreset(nextTemplate)
    setProbe(null)
    if (isEdit) {
      updateField('template', nextTemplate)
      return
    }
    const nextDraft = createDraftFromPreset(nextTemplate)
    setDraft((prev) => ({
      ...nextDraft,
      // 保留用户已输入的凭据和策略开关。
      clientId: prev.clientId,
      clientSecret: prev.clientSecret,
      enabled: prev.enabled,
      identifierFilter: prev.identifierFilter,
      autoLinkUsername: prev.autoLinkUsername,
      autoCreateUsers: prev.autoCreateUsers,
    }))
    // 如果切到自定义模板，清空自动填入的建议 ID 与名称，方便手动输入。
    if (nextPreset.id === 'custom') {
      setDraft((prev) => ({ ...prev, id: '', name: '' }))
    }
  }

  function handleTypeChange(nextType: SsoProviderType) {
    setProbe(null)
    const defaults = nextType === 'oidc' ? preset.oidc : preset.oauth2
    setDraft((prev) => ({
      ...prev,
      type: nextType,
      scopesText: scopesToText(defaults.scopes),
      identifierField: defaults.identifierField,
      displayNameField: defaults.displayNameField,
      emailField: defaults.emailField,
      avatarField: defaults.avatarField,
      issuer: nextType === 'oidc' ? (prev.issuer || preset.oidc.issuer) : prev.issuer,
      authUrl: nextType === 'oauth2' ? (prev.authUrl || preset.oauth2.authUrl) : prev.authUrl,
      tokenUrl: nextType === 'oauth2' ? (prev.tokenUrl || preset.oauth2.tokenUrl) : prev.tokenUrl,
      userInfoUrl: nextType === 'oauth2' ? (prev.userInfoUrl || preset.oauth2.userInfoUrl) : prev.userInfoUrl,
    }))
  }

  async function handleCopyCallback() {
    if (!draft.id.trim()) {
      toastError('请先填写提供商 ID 再复制回调地址。')
      return
    }
    try {
      await navigator.clipboard.writeText(callbackUrl)
      toastSuccess('回调地址已复制。')
    } catch {
      toastError('复制失败，请手动复制。')
    }
  }

  async function handleTestConnection() {
    setError('')
    setProbe(null)
    if (draft.type === 'oidc' && !draft.issuer.trim()) {
      setError('请先填写 Issuer 地址。')
      return
    }
    if (draft.type === 'oauth2' && (!draft.authUrl.trim() || !draft.tokenUrl.trim() || !draft.userInfoUrl.trim())) {
      setError('测试 OAuth2 连接前请填写授权端点、令牌端点和用户信息端点。')
      return
    }
    setProbing(true)
    try {
      const result = await adminTestSsoProvider({
        provider_id: isEdit ? provider?.id : undefined,
        type: draft.type,
        issuer: draft.issuer.trim() || undefined,
        auth_url: draft.authUrl.trim() || undefined,
        token_url: draft.tokenUrl.trim() || undefined,
        user_info_url: draft.userInfoUrl.trim() || undefined,
      })
      setProbe(result)
    } catch (err) {
      setProbe({ ok: false, error: err instanceof ApiRequestError ? err.message : '测试请求失败' })
    } finally {
      setProbing(false)
    }
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault()
    const cleanId = draft.id.trim().toLowerCase()
    const cleanName = draft.name.trim()

    if (!isEdit && !PROVIDER_ID_RE.test(cleanId)) {
      setTab('connection')
      setError('提供商 ID 仅支持 1-32 位小写字母、数字和连字符，且须以字母或数字开头。')
      return
    }
    if (!cleanName) {
      setTab('connection')
      setError('请填写提供商显示名称。')
      return
    }
    if (regexError) {
      setTab('mapping')
      setError(regexError)
      return
    }
    if (draft.enabled) {
      if (!draft.clientId.trim()) {
        setTab('connection')
        setError('启用提供商时必须填写 Client ID。')
        return
      }
      if (!draft.clientSecret.trim() && !(isEdit && provider?.has_secret)) {
        setTab('connection')
        setError('启用提供商时必须填写 Client Secret。')
        return
      }
      if (draft.type === 'oidc' && !draft.issuer.trim()) {
        setTab('connection')
        setError('启用 OIDC 提供商时必须填写 Issuer 地址。')
        return
      }
      if (draft.type === 'oauth2') {
        if (!draft.authUrl.trim() || !draft.tokenUrl.trim() || !draft.userInfoUrl.trim()) {
          setTab('connection')
          setError('启用 OAuth2 提供商时必须填写授权、令牌与用户信息端点。')
          return
        }
        if (!draft.identifierField.trim()) {
          setTab('mapping')
          setError('启用 OAuth2 提供商时必须填写标识符字段（如 login 或 username）。')
          return
        }
      }
    }

    setError('')
    saveMutation.mutate({
      id: isEdit ? undefined : cleanId,
      name: cleanName,
      type: draft.type,
      template: draft.template,
      enabled: draft.enabled,
      issuer: draft.issuer.trim(),
      client_id: draft.clientId.trim(),
      client_secret: draft.clientSecret.trim() || undefined,
      auth_url: draft.authUrl.trim(),
      token_url: draft.tokenUrl.trim(),
      user_info_url: draft.userInfoUrl.trim(),
      scopes: textToScopes(draft.scopesText),
      identifier_field: draft.identifierField.trim(),
      display_name_field: draft.displayNameField.trim(),
      email_field: draft.emailField.trim(),
      avatar_field: draft.avatarField.trim(),
      identifier_filter: draft.identifierFilter.trim(),
      auto_link_username: draft.autoLinkUsername,
      auto_create_users: draft.autoCreateUsers,
      sort_order: provider?.sort_order ?? 0,
    })
  }

  const busy = saveMutation.isPending

  return (
    <DialogWrap
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && !busy) onOpenChange(false)
      }}
      title={isEdit ? `编辑单点登录：${provider?.name ?? ''}` : '添加单点登录提供商'}
      large
      footer={(
        <>
          <Button variant="ghost" disabled={busy} onClick={() => onOpenChange(false)}>取消</Button>
          <Button type="submit" form={formId} disabled={busy}>
            {busy ? '保存中…' : isEdit ? '保存更改' : '添加提供商'}
          </Button>
        </>
      )}
    >
      <form id={formId} onSubmit={handleSubmit} className={css.dialogForm}>
        <Tabs.Root value={tab} onValueChange={(val) => setTab(val as DialogTab)}>
          <Tabs.List aria-label="提供商配置分组">
            <Tabs.Tab value="connection">连接配置</Tabs.Tab>
            <Tabs.Tab value="mapping">
              字段映射与策略
              {hasCustomPolicy ? <span className={css.tabIndicator} aria-hidden="true" /> : null}
            </Tabs.Tab>
          </Tabs.List>

          <Tabs.Panel value="connection">
            <div className={css.tabPanelBody}>
              <FormLayout columns={2}>
                <FormField label="协议类型" required>
                  <Select
                    ariaLabel="协议类型"
                    value={draft.type}
                    disabled={busy}
                    onValueChange={(val) => handleTypeChange(val as SsoProviderType)}
                    options={[
                      { value: 'oidc', label: 'OIDC' },
                      { value: 'oauth2', label: 'OAuth2' },
                    ]}
                  />
                </FormField>
                <FormField label="预设模板">
                  <Select
                    ariaLabel="预设模板"
                    value={draft.template}
                    disabled={busy}
                    onValueChange={(val) => handleTemplateChange(val as SsoTemplateId)}
                    options={SSO_TEMPLATES.map((item) => ({ value: item.id, label: item.label }))}
                  />
                </FormField>
              </FormLayout>

              <FormLayout columns={2}>
                <FormField
                  label="提供商 ID"
                  required
                  info={isEdit ? '创建后不可修改。' : '1-32 位小写字母、数字或连字符，创建后不可修改。'}
                >
                  <Input
                    className={css.monoInput}
                    value={draft.id}
                    disabled={busy || isEdit}
                    onChange={(e) => updateField('id', e.target.value)}
                    placeholder="github"
                    autoFocus={!isEdit}
                  />
                </FormField>
                <FormField label="显示名称" required>
                  <Input
                    value={draft.name}
                    disabled={busy}
                    onChange={(e) => updateField('name', e.target.value)}
                    placeholder="GitHub"
                    autoFocus={isEdit}
                  />
                </FormField>
              </FormLayout>

              <div className={css.callbackBox}>
                <div className={css.callbackHeader}>
                  <span className={css.callbackLabel}>回调地址</span>
                </div>
                <div className={css.callbackRow}>
                  <code className={css.callbackUrl}>{callbackUrl}</code>
                  <Button
                    type="button"
                    variant="secondary"
                    size="small"
                    icon={<IconCopy size={14} />}
                    onClick={() => void handleCopyCallback()}
                  >
                    复制
                  </Button>
                </div>
              </div>

              <FormLayout columns={2}>
                <FormField label="Client ID" required={draft.enabled}>
                  <Input
                    className={css.monoInput}
                    value={draft.clientId}
                    disabled={busy}
                    onChange={(e) => updateField('clientId', e.target.value)}
                    placeholder="client-id"
                  />
                </FormField>
                <FormField
                  label="Client Secret"
                  required={draft.enabled && !(isEdit && provider?.has_secret)}
                  info={isEdit && provider?.has_secret ? '留空保留原密钥。' : undefined}
                >
                  <Input
                    type="password"
                    value={draft.clientSecret}
                    disabled={busy}
                    onChange={(e) => updateField('clientSecret', e.target.value)}
                    placeholder={isEdit && provider?.has_secret ? '••••••••（已设置）' : ''}
                    autoComplete="new-password"
                  />
                </FormField>
              </FormLayout>

              {draft.type === 'oidc' ? (
                <FormLayout columns={2}>
                  <FormField label="Issuer 地址" required={draft.enabled}>
                    <Input
                      className={css.monoInput}
                      value={draft.issuer}
                      disabled={busy}
                      onChange={(e) => updateField('issuer', e.target.value)}
                      placeholder={preset.oidc.issuerPlaceholder}
                    />
                  </FormField>
                  <FormField label="授权范围" info="空格分隔，OIDC 默认包含 openid。">
                    <Input
                      className={css.monoInput}
                      value={draft.scopesText}
                      disabled={busy}
                      onChange={(e) => updateField('scopesText', e.target.value)}
                      placeholder="openid profile email"
                    />
                  </FormField>
                </FormLayout>
              ) : (
                <>
                  <FormLayout columns={2}>
                    <FormField label="授权端点" required={draft.enabled}>
                      <Input
                        className={css.monoInput}
                        value={draft.authUrl}
                        disabled={busy}
                        onChange={(e) => updateField('authUrl', e.target.value)}
                        placeholder="https://github.com/login/oauth/authorize"
                      />
                    </FormField>
                    <FormField label="令牌端点" required={draft.enabled}>
                      <Input
                        className={css.monoInput}
                        value={draft.tokenUrl}
                        disabled={busy}
                        onChange={(e) => updateField('tokenUrl', e.target.value)}
                        placeholder="https://github.com/login/oauth/access_token"
                      />
                    </FormField>
                  </FormLayout>
                  <FormLayout columns={2}>
                    <FormField label="用户信息端点" required={draft.enabled}>
                      <Input
                        className={css.monoInput}
                        value={draft.userInfoUrl}
                        disabled={busy}
                        onChange={(e) => updateField('userInfoUrl', e.target.value)}
                        placeholder="https://api.github.com/user"
                      />
                    </FormField>
                    <FormField label="授权范围" info="空格分隔。">
                      <Input
                        className={css.monoInput}
                        value={draft.scopesText}
                        disabled={busy}
                        onChange={(e) => updateField('scopesText', e.target.value)}
                        placeholder="read:user user:email"
                      />
                    </FormField>
                  </FormLayout>
                </>
              )}

              <div className={css.statusActionRow}>
                <Checkbox
                  label="启用此提供商"
                  checked={draft.enabled}
                  disabled={busy}
                  onChange={(_, data) => updateField('enabled', !!data.checked)}
                />
                <Button
                  type="button"
                  variant="secondary"
                  icon={<IconPlug size={16} />}
                  disabled={probing || busy}
                  onClick={() => void handleTestConnection()}
                >
                  {probing ? '测试中…' : '测试连接'}
                </Button>
              </div>

              {probe?.ok ? (
                <Banner intent="success">
                  连接成功：授权端点 {probe.authorization_endpoint}
                </Banner>
              ) : probe ? (
                <Banner intent="error">连接失败：{probe.error ?? '未知错误'}</Banner>
              ) : null}
            </div>
          </Tabs.Panel>

          <Tabs.Panel value="mapping">
            <div className={css.tabPanelBody}>
              <FormLayout columns={2}>
                <FormField
                  label="标识符字段"
                  required={draft.type === 'oauth2' && draft.enabled}
                  info="支持 a.b 嵌套路径。"
                >
                  <Input
                    className={css.monoInput}
                    value={draft.identifierField}
                    disabled={busy}
                    onChange={(e) => updateField('identifierField', e.target.value)}
                    placeholder={draft.type === 'oidc' ? 'preferred_username' : 'login'}
                  />
                </FormField>
                <FormField label="显示名称字段">
                  <Input
                    className={css.monoInput}
                    value={draft.displayNameField}
                    disabled={busy}
                    onChange={(e) => updateField('displayNameField', e.target.value)}
                    placeholder="name"
                  />
                </FormField>
              </FormLayout>

              <FormLayout columns={2}>
                <FormField label="邮箱字段">
                  <Input
                    className={css.monoInput}
                    value={draft.emailField}
                    disabled={busy}
                    onChange={(e) => updateField('emailField', e.target.value)}
                    placeholder="email"
                  />
                </FormField>
                <FormField label="头像链接字段" info="仅支持 http/https 链接。">
                  <Input
                    className={css.monoInput}
                    value={draft.avatarField}
                    disabled={busy}
                    onChange={(e) => updateField('avatarField', e.target.value)}
                    placeholder={draft.type === 'oidc' ? 'picture' : 'avatar_url'}
                  />
                </FormField>
              </FormLayout>

              <div className={css.sectionGroup}>
                <h4 className={css.sectionGroupTitle}>访问过滤</h4>
                <FormField
                  label="标识符正则"
                  error={regexError}
                  info="留空不限制；仅匹配的外部标识符允许登录或绑定。"
                >
                  <Input
                    className={css.monoInput}
                    value={draft.identifierFilter}
                    disabled={busy}
                    onChange={(e) => updateField('identifierFilter', e.target.value)}
                    placeholder="^[a-z0-9._-]+@example\.com$"
                  />
                </FormField>
              </div>

              <div className={css.sectionGroup}>
                <h4 className={css.sectionGroupTitle}>账号策略</h4>
                <div className={css.toggleBlock}>
                  <Checkbox
                    label="按用户名自动绑定已有账号"
                    checked={draft.autoLinkUsername}
                    disabled={busy}
                    onChange={(_, data) => updateField('autoLinkUsername', !!data.checked)}
                  />
                  <p className={css.toggleHint}>
                    默认关闭；仅对普通账号生效，不会自动绑定管理员账号。
                  </p>
                  {draft.autoLinkUsername ? (
                    <Banner intent="warning">
                      安全提醒：若对接允许开放注册的外部身份提供方（如 GitHub、Google 等），外部同名账号可能接管尚未绑定该提供商的本地普通账号，请仅在受控企业内部 IdP 场景下启用。
                    </Banner>
                  ) : null}
                </div>
                <div className={css.toggleBlock}>
                  <Checkbox
                    label="自动创建新账号"
                    checked={draft.autoCreateUsers}
                    disabled={busy}
                    onChange={(_, data) => updateField('autoCreateUsers', !!data.checked)}
                  />
                  <p className={css.toggleHint}>
                    创建无密码普通账号，不可使用本地密码登录。
                  </p>
                </div>
              </div>
            </div>
          </Tabs.Panel>
        </Tabs.Root>

        {error ? <Banner intent="error">{error}</Banner> : null}
      </form>
    </DialogWrap>
  )
}
