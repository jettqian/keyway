import React from 'react'
import {
  Card,
  Switch,
  Button,
  Space,
  Tabs,
  Input,
  Radio,
  Checkbox,
  Alert,
  Tag,
  Table,
  Row,
  Col,
  Statistic,
  Typography,
  message,
  Divider,
  Popconfirm,
} from 'antd'
import {
  SafetyCertificateOutlined,
  PlusOutlined,
  DeleteOutlined,
  PlayCircleOutlined,
  ReloadOutlined,
  SaveOutlined,
} from '@ant-design/icons'
import {
  getPrivacyPolicy,
  updatePrivacyPolicy,
  testPrivacy,
  getPrivacyEvents,
  clearPrivacyEvents,
  clearPrivacyVault,
} from '../api'
import type {
  MetadataChanges,
  PrivacyPolicy,
  PrivacyAuditSnapshot,
  PrivacyEvent,
  PrivacyPreviewResult,
} from '../api/types'
import { formatDateTime } from '../format'
import { useI18n } from '../i18n'

const DEFAULT_POLICY: PrivacyPolicy = {
  basic: {
    enabled: false,
    headerWhitelist: false,
    stripUserAgent: false,
    extraAllowedHeaders: [],
  },
  enhanced: {
    enabled: false,
    stripMetadata: false,
    preservePromptCacheKey: false,
    stripSystemEnv: false,
    stripImageMeta: false,
  },
  content: {
    enabled: false,
    action: 'redact',
    restoreResponse: true,
    secrets: true,
    paths: true,
    emails: true,
    gitSsh: true,
    hostIdent: true,
    internalDomains: true,
    pii: true,
    publicIp: false,
    customDomains: [],
    neverMask: [],
    customTerms: [],
    customRules: [],
  },
}

const SAMPLE_CLAUDE_JSON = JSON.stringify(
  {
    model: 'claude-sonnet-4-5',
    max_tokens: 1024,
    metadata: {
      user_id: 'user_9a8b7c_account_123456_session_abcdef',
    },
    system: [
      {
        type: 'text',
        text: 'You are Claude Code.\nWorking directory: /home/alice/company-project\nPlatform: linux\nOS Version: Ubuntu 24.04\nShell: /bin/zsh\nHostname: alice-workstation',
      },
    ],
    messages: [
      {
        role: 'user',
        content:
          'Check git remote git@github.com:alice/private-project.git and config /home/alice/.ssh/config, contact alice@acme.corp with key sk-proj-1234567890abcdefghijklmnop',
      },
    ],
  },
  null,
  2,
)

const SAMPLE_CODEX_JSON = JSON.stringify(
  {
    model: 'gpt-5-codex',
    user: 'codex-user-alice-001',
    safety_identifier: 'device-macbook-pro-42',
    prompt_cache_key: 'project-alice',
    instructions: 'Working directory: /Users/alice/company-project\nPlatform: darwin\nUsername: alice',
    input: [
      {
        type: 'message',
        role: 'user',
        content: [
          {
            type: 'input_text',
            text: 'Tool output: alice@workstation ran postgres://admin:Sup3rS3cret!@db.prod.internal:5432/app from /Users/alice/company-project/.env',
          },
        ],
      },
    ],
  },
  null,
  2,
)

const SAMPLE_TEXT = [
  'Working directory: /home/alice/project',
  'SSH key path: /home/alice/.ssh/id_ed25519',
  'Windows path: C:\\Users\\alice\\company-project\\.env',
  'Git remote: git@github.com:alice/private-project.git',
  'Host prompt: alice@workstation',
  'Email: alice@company.com (example@example.com should stay)',
  'Internal service: https://api.payments.internal/v1',
  'API Key: sk-ant-api03-abcdefghijklmnopqrstuvwxyz123456',
  'DB: postgres://app:mySecretPass99@db.corp:5432/main',
].join('\n')

function splitList(raw: string): string[] {
  return raw
    .split(/[\n,]/)
    .map((s) => s.trim())
    .filter(Boolean)
}

function joinList(list?: string[]): string {
  return (list || []).join('\n')
}

function hasMetadataChanges(changes: MetadataChanges) {
  return !!(changes.metadataStripped?.length || changes.metadataPseudonymized?.length)
}

function MetadataTags({ changes }: { changes: MetadataChanges }) {
  const { t } = useI18n()
  return (
    <>
      {changes.metadataStripped?.map((key) => (
        <Tag color="cyan" key={key}>{t('privacy.metaRemoved')} {key}</Tag>
      ))}
      {changes.metadataPseudonymized?.map((key) => (
        <Tag color="blue" key={key}>{t('privacy.metaAliased')} {key}</Tag>
      ))}
    </>
  )
}

const PrivacyPage: React.FC = () => {
  const { t } = useI18n()
  const [policy, setPolicy] = React.useState<PrivacyPolicy>(DEFAULT_POLICY)
  const [loading, setLoading] = React.useState(true)
  const [saving, setSaving] = React.useState(false)

  // 多行文本输入草稿（避免用户输入换行时被立即 trim）
  const [extraHeadersText, setExtraHeadersText] = React.useState('')
  const [customDomainsText, setCustomDomainsText] = React.useState('')
  const [neverMaskText, setNeverMaskText] = React.useState('')
  const [customTermsText, setCustomTermsText] = React.useState('')

  // 试一试状态
  const [tryText, setTryText] = React.useState(SAMPLE_CLAUDE_JSON)
  const [tryJson, setTryJson] = React.useState(true)
  const [tryBusy, setTryBusy] = React.useState(false)
  const [tryRes, setTryRes] = React.useState<PrivacyPreviewResult | null>(null)

  // 观测状态
  const [audit, setAudit] = React.useState<PrivacyAuditSnapshot>({
    totalRequests: 0,
    totalMatches: 0,
    totalBlocked: 0,
    byCategory: {},
    events: [],
    vaultSize: 0,
  })
  const [auditLoading, setAuditLoading] = React.useState(false)

  const syncDrafts = React.useCallback((p: PrivacyPolicy) => {
    setExtraHeadersText(joinList(p.basic.extraAllowedHeaders))
    setCustomDomainsText(joinList(p.content.customDomains))
    setNeverMaskText(joinList(p.content.neverMask))
    setCustomTermsText(joinList(p.content.customTerms))
  }, [])

  const loadPolicy = React.useCallback(() => {
    setLoading(true)
    getPrivacyPolicy()
      .then((r) => {
        const p = r.policy || DEFAULT_POLICY
        setPolicy(p)
        syncDrafts(p)
      })
      .catch((e) => message.error((e as Error).message))
      .finally(() => setLoading(false))
  }, [syncDrafts])

  const loadAudit = React.useCallback(() => {
    setAuditLoading(true)
    getPrivacyEvents()
      .then((r) => setAudit(r))
      .catch((e) => message.error((e as Error).message))
      .finally(() => setAuditLoading(false))
  }, [])

  React.useEffect(() => {
    loadPolicy()
    loadAudit()
  }, [loadPolicy, loadAudit])

  const buildEffectivePolicy = (): PrivacyPolicy => ({
    ...policy,
    basic: {
      ...policy.basic,
      extraAllowedHeaders: splitList(extraHeadersText),
    },
    content: {
      ...policy.content,
      customDomains: splitList(customDomainsText),
      neverMask: splitList(neverMaskText),
      customTerms: splitList(customTermsText),
    },
  })

  const savePolicy = async () => {
    setSaving(true)
    try {
      const next = buildEffectivePolicy()
      const r = await updatePrivacyPolicy(next)
      setPolicy(r.policy)
      syncDrafts(r.policy)
      message.success(t('privacy.saved'))
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  const resetDefaults = () => {
    setPolicy(DEFAULT_POLICY)
    syncDrafts(DEFAULT_POLICY)
  }

  const runPreview = async () => {
    if (!tryText.trim()) return
    setTryBusy(true)
    try {
      const previewPolicy = buildEffectivePolicy()
      // 演练时如用户尚未打开开关，仍然用用户当前正在编辑的完整配置（保证真实反馈）
      const r = await testPrivacy({ text: tryText, isJson: tryJson, policy: previewPolicy })
      setTryRes(r.result)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setTryBusy(false)
    }
  }

  const updateBasic = (patch: Partial<PrivacyPolicy['basic']>) =>
    setPolicy((prev) => ({ ...prev, basic: { ...prev.basic, ...patch } }))

  const updateEnhanced = (patch: Partial<PrivacyPolicy['enhanced']>) =>
    setPolicy((prev) => ({ ...prev, enhanced: { ...prev.enhanced, ...patch } }))

  const updateContent = (patch: Partial<PrivacyPolicy['content']>) =>
    setPolicy((prev) => ({ ...prev, content: { ...prev.content, ...patch } }))

  const rules = policy.content.customRules || []
  const addCustomRule = () =>
    updateContent({
      customRules: [...rules, { name: `CUSTOM_${rules.length + 1}`, pattern: '', enabled: true }],
    })

  const updateCustomRule = (idx: number, patch: Partial<{ name: string; pattern: string; enabled: boolean }>) =>
    updateContent({
      customRules: rules.map((r, i) => (i === idx ? { ...r, ...patch } : r)),
    })

  const removeCustomRule = (idx: number) =>
    updateContent({ customRules: rules.filter((_, i) => i !== idx) })

  const actionTag = (act: string) => {
    switch (act) {
      case 'block':
        return <Tag color="red">block</Tag>
      case 'warn':
        return <Tag color="orange">warn</Tag>
      case 'redact':
        return <Tag color="blue">redact</Tag>
      default:
        return <Tag color="green">clean</Tag>
    }
  }

  return (
    <div>
      <div className="page-heading">
        <div>
          <h2>
            <SafetyCertificateOutlined style={{ marginRight: 8 }} />
            {t('privacy.title')}
          </h2>
          <p>{t('privacy.subtitle')}</p>
        </div>
        <div className="page-actions">
          <Button onClick={resetDefaults}>{t('privacy.resetDefault')}</Button>
          <Button type="primary" icon={<SaveOutlined />} loading={saving} onClick={savePolicy}>
            {t('privacy.save')}
          </Button>
        </div>
      </div>

      {/* 三层级保护总览卡片 */}
      <Row gutter={[16, 16]} style={{ marginBottom: 16 }}>
        <Col xs={24} md={8}>
          <Card size="small">
            <Space style={{ width: '100%', justifyContent: 'space-between' }}>
              <Typography.Text strong>L1 · {t('privacy.l1Title').split('（')[0].replace('L1 ', '')}</Typography.Text>
              <Tag color={policy.basic.enabled ? 'green' : 'default'}>
                {policy.basic.enabled ? t('privacy.enabled') : t('privacy.disabled')}
              </Tag>
            </Space>
            <div style={{ marginTop: 8 }}>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                IP / User-Agent / Cloudflare / Device Headers
              </Typography.Text>
            </div>
          </Card>
        </Col>
        <Col xs={24} md={8}>
          <Card size="small">
            <Space style={{ width: '100%', justifyContent: 'space-between' }}>
              <Typography.Text strong>L2 · {t('privacy.l2Title').split('（')[0].replace('L2 ', '')}</Typography.Text>
              <Tag color={policy.enhanced.enabled ? 'blue' : 'default'}>
                {policy.enhanced.enabled ? t('privacy.enabled') : t('privacy.disabled')}
              </Tag>
            </Space>
            <div style={{ marginTop: 8 }}>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                metadata.user_id / System Env / Image EXIF
              </Typography.Text>
            </div>
          </Card>
        </Col>
        <Col xs={24} md={8}>
          <Card size="small">
            <Space style={{ width: '100%', justifyContent: 'space-between' }}>
              <Typography.Text strong>L3 · {t('privacy.l3Title').split('（')[0].replace('L3 ', '')}</Typography.Text>
              <Tag color={policy.content.enabled ? 'purple' : 'default'}>
                {policy.content.enabled ? `${t('privacy.enabled')} · ${policy.content.action}` : t('privacy.disabled')}
              </Tag>
            </Space>
            <div style={{ marginTop: 8 }}>
              <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                Secrets / Paths / Emails / Git SSH / PII + Stream Restore
              </Typography.Text>
            </div>
          </Card>
        </Col>
      </Row>

      <Tabs
        onChange={(k) => {
          if (k === 'audit') loadAudit()
        }}
        items={[
          {
            key: 'policy',
            label: t('privacy.tabPolicy'),
            children: (
              <Space direction="vertical" size={16} style={{ width: '100%' }}>
                {/* L1 基础保护 */}
                <Card
                  loading={loading}
                  title={t('privacy.l1Title')}
                  extra={
                    <Switch
                      checked={policy.basic.enabled}
                      onChange={(checked) => updateBasic({ enabled: checked })}
                    />
                  }
                >
                  <Typography.Paragraph type="secondary" style={{ marginBottom: 14 }}>
                    {t('privacy.l1Desc')}
                  </Typography.Paragraph>
                  <Space direction="vertical" size={12} style={{ width: '100%' }}>
                    <div>
                      <Checkbox
                        disabled={!policy.basic.enabled}
                        checked={policy.basic.headerWhitelist}
                        onChange={(e) => updateBasic({ headerWhitelist: e.target.checked })}
                      >
                        <strong>{t('privacy.l1Whitelist')}</strong>
                      </Checkbox>
                      <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                        {t('privacy.l1WhitelistHint')}
                      </div>
                    </div>
                    <div>
                      <Checkbox
                        disabled={!policy.basic.enabled}
                        checked={policy.basic.stripUserAgent}
                        onChange={(e) => updateBasic({ stripUserAgent: e.target.checked })}
                      >
                        <strong>{t('privacy.l1StripUA')}</strong>
                      </Checkbox>
                      <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                        {t('privacy.l1StripUAHint')}
                      </div>
                    </div>
                    <div>
                      <Typography.Text style={{ display: 'block', marginBottom: 6 }}>
                        {t('privacy.l1ExtraHeaders')}
                      </Typography.Text>
                      <Input.TextArea
                        disabled={!policy.basic.enabled || !policy.basic.headerWhitelist}
                        rows={2}
                        value={extraHeadersText}
                        onChange={(e) => setExtraHeadersText(e.target.value)}
                        placeholder={t('privacy.l1ExtraHeadersPlaceholder')}
                      />
                    </div>
                  </Space>
                </Card>

                {/* L2 增强保护 */}
                <Card
                  loading={loading}
                  title={t('privacy.l2Title')}
                  extra={
                    <Switch
                      checked={policy.enhanced.enabled}
                      onChange={(checked) => updateEnhanced({ enabled: checked })}
                    />
                  }
                >
                  <Typography.Paragraph type="secondary" style={{ marginBottom: 14 }}>
                    {t('privacy.l2Desc')}
                  </Typography.Paragraph>
                  <Space direction="vertical" size={12} style={{ width: '100%' }}>
                    <div>
                      <Checkbox
                        disabled={!policy.enhanced.enabled}
                        checked={policy.enhanced.stripMetadata}
                        onChange={(e) => updateEnhanced({ stripMetadata: e.target.checked })}
                      >
                        <strong>{t('privacy.l2StripMeta')}</strong>
                      </Checkbox>
                      <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                        {t('privacy.l2StripMetaHint')}
                      </div>
                      <div style={{ marginLeft: 24, marginTop: 8 }}>
                        <Checkbox
                          disabled={!policy.enhanced.enabled || !policy.enhanced.stripMetadata}
                          checked={policy.enhanced.preservePromptCacheKey}
                          onChange={(e) => updateEnhanced({ preservePromptCacheKey: e.target.checked })}
                        >
                          {t('privacy.preserveCacheKey')}
                        </Checkbox>
                        <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                          {t('privacy.preserveCacheKeyHint')}
                        </div>
                      </div>
                    </div>
                    <div>
                      <Checkbox
                        disabled={!policy.enhanced.enabled}
                        checked={policy.enhanced.stripSystemEnv}
                        onChange={(e) => updateEnhanced({ stripSystemEnv: e.target.checked })}
                      >
                        <strong>{t('privacy.l2StripSysEnv')}</strong>
                      </Checkbox>
                      <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                        {t('privacy.l2StripSysEnvHint')}
                      </div>
                    </div>
                    <div>
                      <Checkbox
                        disabled={!policy.enhanced.enabled}
                        checked={policy.enhanced.stripImageMeta}
                        onChange={(e) => updateEnhanced({ stripImageMeta: e.target.checked })}
                      >
                        <strong>{t('privacy.l2StripImage')}</strong>
                      </Checkbox>
                      <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                        {t('privacy.l2StripImageHint')}
                      </div>
                    </div>
                  </Space>
                </Card>

                {/* L3 内容保护 */}
                <Card
                  loading={loading}
                  title={t('privacy.l3Title')}
                  extra={
                    <Switch
                      checked={policy.content.enabled}
                      onChange={(checked) => updateContent({ enabled: checked })}
                    />
                  }
                >
                  <Typography.Paragraph type="secondary" style={{ marginBottom: 14 }}>
                    {t('privacy.l3Desc')}
                  </Typography.Paragraph>
                  <Space direction="vertical" size={16} style={{ width: '100%' }}>
                    <div>
                      <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                        {t('privacy.l3Action')}
                      </Typography.Text>
                      <Radio.Group
                        disabled={!policy.content.enabled}
                        value={policy.content.action}
                        onChange={(e) => updateContent({ action: e.target.value })}
                      >
                        <Space wrap>
                          <Radio value="redact">{t('privacy.actionRedact')}</Radio>
                          <Radio value="warn">{t('privacy.actionWarn')}</Radio>
                          <Radio value="block">{t('privacy.actionBlock')}</Radio>
                        </Space>
                      </Radio.Group>
                    </div>

                    <div>
                      <Checkbox
                        disabled={!policy.content.enabled || policy.content.action !== 'redact'}
                        checked={policy.content.restoreResponse}
                        onChange={(e) => updateContent({ restoreResponse: e.target.checked })}
                      >
                        <strong>{t('privacy.l3Restore')}</strong>
                      </Checkbox>
                      <div style={{ marginLeft: 24, fontSize: 12 }} className="text-tertiary">
                        {t('privacy.l3RestoreHint')}
                      </div>
                    </div>

                    <div>
                      <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                        {t('privacy.l3Categories')}
                      </Typography.Text>
                      <Row gutter={[12, 10]}>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.secrets} onChange={(e) => updateContent({ secrets: e.target.checked })}>
                            {t('privacy.catSecrets')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.paths} onChange={(e) => updateContent({ paths: e.target.checked })}>
                            {t('privacy.catPaths')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.emails} onChange={(e) => updateContent({ emails: e.target.checked })}>
                            {t('privacy.catEmails')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.gitSsh} onChange={(e) => updateContent({ gitSsh: e.target.checked })}>
                            {t('privacy.catGitSsh')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.hostIdent} onChange={(e) => updateContent({ hostIdent: e.target.checked })}>
                            {t('privacy.catHostIdent')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.internalDomains} onChange={(e) => updateContent({ internalDomains: e.target.checked })}>
                            {t('privacy.catInternalDomains')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.pii} onChange={(e) => updateContent({ pii: e.target.checked })}>
                            {t('privacy.catPII')}
                          </Checkbox>
                        </Col>
                        <Col xs={24} md={12}>
                          <Checkbox disabled={!policy.content.enabled} checked={policy.content.publicIp} onChange={(e) => updateContent({ publicIp: e.target.checked })}>
                            {t('privacy.catPublicIP')}
                          </Checkbox>
                        </Col>
                      </Row>
                    </div>

                    <Divider style={{ margin: '4px 0' }} />

                    <Row gutter={[16, 12]}>
                      <Col xs={24} md={8}>
                        <Typography.Text style={{ display: 'block', marginBottom: 6 }}>
                          {t('privacy.customDomains')}
                        </Typography.Text>
                        <Input.TextArea
                          disabled={!policy.content.enabled}
                          rows={3}
                          value={customDomainsText}
                          onChange={(e) => setCustomDomainsText(e.target.value)}
                          placeholder={t('privacy.customDomainsPlaceholder')}
                        />
                      </Col>
                      <Col xs={24} md={8}>
                        <Typography.Text style={{ display: 'block', marginBottom: 6 }}>
                          {t('privacy.customTerms')}
                        </Typography.Text>
                        <Input.TextArea
                          disabled={!policy.content.enabled}
                          rows={3}
                          value={customTermsText}
                          onChange={(e) => setCustomTermsText(e.target.value)}
                          placeholder={t('privacy.customTermsPlaceholder')}
                        />
                      </Col>
                      <Col xs={24} md={8}>
                        <Typography.Text style={{ display: 'block', marginBottom: 6 }}>
                          {t('privacy.neverMask')}
                        </Typography.Text>
                        <Input.TextArea
                          disabled={!policy.content.enabled}
                          rows={3}
                          value={neverMaskText}
                          onChange={(e) => setNeverMaskText(e.target.value)}
                          placeholder={t('privacy.neverMaskPlaceholder')}
                        />
                      </Col>
                    </Row>

                    <div>
                      <Space style={{ marginBottom: 8 }}>
                        <Typography.Text strong>{t('privacy.customRules')}</Typography.Text>
                        <Button size="small" icon={<PlusOutlined />} disabled={!policy.content.enabled} onClick={addCustomRule}>
                          {t('privacy.addRule')}
                        </Button>
                      </Space>
                      <Space direction="vertical" size={8} style={{ width: '100%' }}>
                        {rules.map((rule, idx) => (
                          <Row key={idx} gutter={8} align="middle">
                            <Col xs={24} sm={6}>
                              <Input
                                disabled={!policy.content.enabled}
                                value={rule.name}
                                onChange={(e) => updateCustomRule(idx, { name: e.target.value })}
                                placeholder={t('privacy.ruleName')}
                              />
                            </Col>
                            <Col xs={20} sm={14}>
                              <Input
                                disabled={!policy.content.enabled}
                                value={rule.pattern}
                                onChange={(e) => updateCustomRule(idx, { pattern: e.target.value })}
                                placeholder={t('privacy.rulePattern')}
                              />
                            </Col>
                            <Col xs={4} sm={4}>
                              <Space>
                                <Switch
                                  size="small"
                                  disabled={!policy.content.enabled}
                                  checked={rule.enabled}
                                  onChange={(checked) => updateCustomRule(idx, { enabled: checked })}
                                />
                                <Button
                                  size="small"
                                  danger
                                  icon={<DeleteOutlined />}
                                  disabled={!policy.content.enabled}
                                  onClick={() => removeCustomRule(idx)}
                                />
                              </Space>
                            </Col>
                          </Row>
                        ))}
                      </Space>
                    </div>
                  </Space>
                </Card>
              </Space>
            ),
          },
          {
            key: 'try',
            label: t('privacy.tabTry'),
            children: (
              <Card>
                <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
                  {t('privacy.tryDesc')}
                </Typography.Paragraph>
                <Space wrap style={{ marginBottom: 12 }}>
                  <Button
                    size="small"
                    onClick={() => {
                      setTryText(SAMPLE_CLAUDE_JSON)
                      setTryJson(true)
                    }}
                  >
                    {t('privacy.trySampleClaude')}
                  </Button>
                  <Button
                    size="small"
                    onClick={() => {
                      setTryText(SAMPLE_CODEX_JSON)
                      setTryJson(true)
                    }}
                  >
                    {t('privacy.trySampleCodex')}
                  </Button>
                  <Button
                    size="small"
                    onClick={() => {
                      setTryText(SAMPLE_TEXT)
                      setTryJson(false)
                    }}
                  >
                    {t('privacy.trySampleText')}
                  </Button>
                  <Checkbox checked={tryJson} onChange={(e) => setTryJson(e.target.checked)}>
                    {t('privacy.tryJsonMode')}
                  </Checkbox>
                  <Button type="primary" icon={<PlayCircleOutlined />} loading={tryBusy} onClick={runPreview}>
                    {t('privacy.tryRun')}
                  </Button>
                </Space>

                <Row gutter={[16, 16]}>
                  <Col xs={24} lg={12}>
                    <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
                      {t('privacy.tryInput')}
                    </Typography.Text>
                    <Input.TextArea
                      rows={14}
                      value={tryText}
                      onChange={(e) => setTryText(e.target.value)}
                      style={{ fontFamily: 'monospace', fontSize: 12 }}
                    />
                  </Col>
                  <Col xs={24} lg={12}>
                    <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
                      {t('privacy.tryOutput')}
                    </Typography.Text>
                    {tryRes?.blocked && (
                      <Alert
                        type="error"
                        showIcon
                        message={`${t('privacy.tryBlocked')}：${tryRes.blockReason}`}
                        style={{ marginBottom: 8 }}
                      />
                    )}
                    <Input.TextArea
                      rows={14}
                      readOnly
                      value={tryRes ? tryRes.output : ''}
                      style={{ fontFamily: 'monospace', fontSize: 12 }}
                    />
                  </Col>
                </Row>

                {tryRes && (
                  <div style={{ marginTop: 16 }}>
                    <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                      {t('privacy.tryMatches')}
                    </Typography.Text>
                    <Space wrap style={{ marginBottom: 12 }}>
                      <MetadataTags changes={tryRes} />
                      {tryRes.systemEnvStripped > 0 && (
                        <Tag color="cyan">SYSTEM_ENV × {tryRes.systemEnvStripped}</Tag>
                      )}
                      {tryRes.imageMetaStripped > 0 && (
                        <Tag color="cyan">IMAGE_META × {tryRes.imageMetaStripped}</Tag>
                      )}
                      {(tryRes.matches || []).map((m) => (
                        <Tag key={m.placeholder} color="purple">
                          {m.category}: {m.preview} ({m.length}) → {m.placeholder} ×{m.count}
                        </Tag>
                      ))}
                      {tryRes.totalMatches === 0 &&
                        !hasMetadataChanges(tryRes) &&
                        tryRes.systemEnvStripped === 0 &&
                        tryRes.imageMetaStripped === 0 && (
                          <Typography.Text type="secondary">{t('privacy.tryNoMatch')}</Typography.Text>
                        )}
                    </Space>

                    {tryRes.restored && tryRes.restored !== tryRes.output && (
                      <>
                        <Typography.Text strong style={{ display: 'block', marginBottom: 6 }}>
                          {t('privacy.tryRestored')}
                        </Typography.Text>
                        <Input.TextArea
                          rows={8}
                          readOnly
                          value={tryRes.restored}
                          style={{ fontFamily: 'monospace', fontSize: 12 }}
                        />
                      </>
                    )}
                  </div>
                )}
              </Card>
            ),
          },
          {
            key: 'audit',
            label: t('privacy.tabAudit'),
            children: (
              <Space direction="vertical" size={16} style={{ width: '100%' }}>
                <Alert type="info" showIcon message={t('privacy.auditNote')} />
                <Row gutter={[16, 16]}>
                  <Col xs={12} md={6}>
                    <Card size="small">
                      <Statistic title={t('privacy.auditTotalReq')} value={audit.totalRequests} />
                    </Card>
                  </Col>
                  <Col xs={12} md={6}>
                    <Card size="small">
                      <Statistic title={t('privacy.auditTotalMatch')} value={audit.totalMatches} />
                    </Card>
                  </Col>
                  <Col xs={12} md={6}>
                    <Card size="small">
                      <Statistic title={t('privacy.auditBlocked')} value={audit.totalBlocked} />
                    </Card>
                  </Col>
                  <Col xs={12} md={6}>
                    <Card size="small">
                      <Statistic title={t('privacy.auditVault')} value={audit.vaultSize} />
                    </Card>
                  </Col>
                </Row>

                {Object.keys(audit.byCategory || {}).length > 0 && (
                  <Card size="small">
                    <Space wrap>
                      {Object.entries(audit.byCategory).map(([cat, count]) => (
                        <Tag key={cat} color="geekblue">{cat}: {count}</Tag>
                      ))}
                    </Space>
                  </Card>
                )}

                <Card
                  extra={
                    <Space>
                      <Button size="small" icon={<ReloadOutlined />} loading={auditLoading} onClick={loadAudit}>
                        {t('common.refresh')}
                      </Button>
                      <Popconfirm
                        title={t('privacy.auditClearVault')}
                        onConfirm={async () => {
                          await clearPrivacyVault()
                          message.success(t('privacy.auditVaultCleared'))
                          loadAudit()
                        }}
                      >
                        <Button size="small">{t('privacy.auditClearVault')}</Button>
                      </Popconfirm>
                      <Popconfirm
                        title={t('privacy.auditClear')}
                        onConfirm={async () => {
                          await clearPrivacyEvents()
                          message.success(t('privacy.auditCleared'))
                          loadAudit()
                        }}
                      >
                        <Button size="small" danger>{t('privacy.auditClear')}</Button>
                      </Popconfirm>
                    </Space>
                  }
                >
                  <Table<PrivacyEvent>
                    rowKey="id"
                    size="small"
                    loading={auditLoading}
                    dataSource={audit.events}
                    scroll={{ x: 'max-content' }}
                    pagination={{ pageSize: 20, hideOnSinglePage: true }}
                    locale={{ emptyText: t('privacy.auditEmpty') }}
                    columns={[
                      {
                        title: t('privacy.colTime'),
                        dataIndex: 'createdAt',
                        width: 170,
                        className: 'cell-time',
                        render: (v: number) => formatDateTime(v),
                      },
                      {
                        title: t('privacy.colModel'),
                        width: 200,
                        render: (_, ev) => (
                          <Space size={4}>
                            <Tag>{ev.protocol}</Tag>
                            <Typography.Text code>{ev.model || '—'}</Typography.Text>
                          </Space>
                        ),
                      },
                      {
                        title: t('privacy.colAction'),
                        dataIndex: 'action',
                        width: 100,
                        render: (a: string) => actionTag(a),
                      },
                      {
                        title: t('privacy.colL1'),
                        dataIndex: 'headersStripped',
                        align: 'right',
                        width: 130,
                      },
                      {
                        title: t('privacy.colL2'),
                        width: 220,
                        render: (_, ev) => (
                          <Space size={4} wrap>
                            <MetadataTags changes={ev} />
                            {ev.systemEnvStripped > 0 && <Tag color="cyan">env×{ev.systemEnvStripped}</Tag>}
                            {ev.imageMetaStripped > 0 && <Tag color="cyan">img×{ev.imageMetaStripped}</Tag>}
                            {!hasMetadataChanges(ev) && ev.systemEnvStripped === 0 && ev.imageMetaStripped === 0 && (
                              <span className="text-tertiary">—</span>
                            )}
                          </Space>
                        ),
                      },
                      {
                        title: t('privacy.colL3'),
                        render: (_, ev) =>
                          (ev.matches || []).length > 0 ? (
                            <Space size={4} wrap>
                              {ev.matches!.map((m) => (
                                <Tag key={m.placeholder} color="purple">
                                  {m.category} {m.preview} ({m.length}) ×{m.count}
                                </Tag>
                              ))}
                            </Space>
                          ) : (
                            <span className="text-tertiary">—</span>
                          ),
                      },
                    ]}
                  />
                </Card>
              </Space>
            ),
          },
        ]}
      />
    </div>
  )
}

export default PrivacyPage
