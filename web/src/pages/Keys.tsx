import React from 'react'
import {
  Table,
  Button,
  Modal,
  Form,
  Input,
  Tag,
  message,
  Popconfirm,
  Space,
  Steps,
  Alert,
  Typography,
  Segmented,
  Select,
  Spin,
} from 'antd'
import { PlusOutlined, SyncOutlined, CopyOutlined, ExportOutlined } from '@ant-design/icons'
import {
  listKeys,
  createKey,
  updateKey,
  updateKeyStatus,
  deleteKey,
  refreshKey,
  listPublicProxies,
  startChatGPTLogin,
  completeChatGPTLogin,
  startChatGPTDeviceLogin,
  pollChatGPTDeviceLogin,
  startClaudeLogin,
  completeClaudeLogin,
} from '../api'
import type { ApiKey, DeviceLoginSession, OAuthProxyOptions, PublicProxy } from '../api/types'
import { copyText } from '../copy'
import { formatDateTime } from '../format'
import { useI18n } from '../i18n'

const PROXY_DIRECT = 'direct'
const PROXY_CUSTOM = 'custom'

const KeysPage: React.FC = () => {
  const { t } = useI18n()
  const [keys, setKeys] = React.useState<ApiKey[]>([])
  const [loading, setLoading] = React.useState(true)
  const [modalOpen, setModalOpen] = React.useState(false)
  const [editing, setEditing] = React.useState<ApiKey | null>(null)
  const [form] = Form.useForm()

  // 可选公共代理（登录向导使用，不含明文 URL）
  const [publicProxies, setPublicProxies] = React.useState<PublicProxy[]>([])
  const [proxyMode, setProxyMode] = React.useState<string>(PROXY_DIRECT)
  const [customProxyUrl, setCustomProxyUrl] = React.useState('')

  // ChatGPT 登录向导状态（支持 device 设备码 / callback 回调链接）
  const [wizardOpen, setWizardOpen] = React.useState(false)
  const [chatgptMode, setChatgptMode] = React.useState<'device' | 'callback'>('device')
  const [wizardStep, setWizardStep] = React.useState(0)
  const [authUrl, setAuthUrl] = React.useState('')
  const [callbackUrl, setCallbackUrl] = React.useState('')
  const [accountName, setAccountName] = React.useState('')
  const [wizardBusy, setWizardBusy] = React.useState(false)
  const [deviceSession, setDeviceSession] = React.useState<DeviceLoginSession | null>(null)
  const [deviceStatus, setDeviceStatus] = React.useState<'idle' | 'polling' | 'expired'>('idle')
  const [deviceInterval, setDeviceInterval] = React.useState(5)

  // Claude 登录向导状态（步骤 0 打开官方授权页 / 步骤 1 粘贴授权码）
  const [claudeOpen, setClaudeOpen] = React.useState(false)
  const [claudeStep, setClaudeStep] = React.useState(0)
  const [claudeAuthUrl, setClaudeAuthUrl] = React.useState('')
  const [claudeAuthCode, setClaudeAuthCode] = React.useState('')
  const [claudeName, setClaudeName] = React.useState('')
  const [claudeBusy, setClaudeBusy] = React.useState(false)

  // 轮询定时器与最新引用（避免 closure 读到旧 name/proxy）
  const pollTimerRef = React.useRef<number | null>(null)
  const accountNameRef = React.useRef('')
  accountNameRef.current = accountName

  const buildProxyOptions = React.useCallback((): OAuthProxyOptions | undefined => {
    if (proxyMode === PROXY_DIRECT) return undefined
    if (proxyMode === PROXY_CUSTOM) {
      const trimmed = customProxyUrl.trim()
      return trimmed ? { proxyUrl: trimmed } : undefined
    }
    const id = Number(proxyMode)
    return Number.isFinite(id) && id > 0 ? { proxyId: id } : undefined
  }, [proxyMode, customProxyUrl])

  const proxyOptionsRef = React.useRef<OAuthProxyOptions | undefined>(undefined)
  proxyOptionsRef.current = buildProxyOptions()

  const stopDevicePolling = React.useCallback(() => {
    if (pollTimerRef.current !== null) {
      window.clearTimeout(pollTimerRef.current)
      pollTimerRef.current = null
    }
  }, [])

  React.useEffect(() => stopDevicePolling, [stopDevicePolling])

  const refresh = React.useCallback(() => {
    setLoading(true)
    listKeys()
      .then((r) => setKeys(r.keys))
      .catch((e) => message.error((e as Error).message))
      .finally(() => setLoading(false))
  }, [])

  React.useEffect(refresh, [refresh])

  const loadProxies = React.useCallback(() => {
    listPublicProxies()
      .then((r) => setPublicProxies(r.proxies || []))
      .catch(() => setPublicProxies([]))
  }, [])

  const openCreate = () => {
    setEditing(null)
    form.resetFields()
    form.setFieldsValue({ name: '', value: '', note: '' })
    setModalOpen(true)
  }

  const openEdit = (k: ApiKey) => {
    setEditing(k)
    form.setFieldsValue({ name: k.name, note: k.note, value: '' })
    setModalOpen(true)
  }

  const submit = async () => {
    const values = await form.validateFields()
    try {
      if (editing) {
        await updateKey(editing.id, values)
        message.success(t('common.updated'))
      } else {
        await createKey(values)
        message.success(t('common.created'))
      }
      setModalOpen(false)
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  // ---------- ChatGPT 向导 ----------

  const closeChatGPTWizard = React.useCallback(() => {
    stopDevicePolling()
    setWizardOpen(false)
    setDeviceSession(null)
    setDeviceStatus('idle')
  }, [stopDevicePolling])

  const openChatGPTWizard = () => {
    stopDevicePolling()
    loadProxies()
    setChatgptMode('device')
    setWizardStep(0)
    setAuthUrl('')
    setCallbackUrl('')
    setAccountName('')
    setDeviceSession(null)
    setDeviceStatus('idle')
    setDeviceInterval(5)
    setWizardOpen(true)
  }

  const schedulePoll = React.useCallback(
    (sessionId: string, delaySec: number) => {
      stopDevicePolling()
      pollTimerRef.current = window.setTimeout(async () => {
        try {
          const r = await pollChatGPTDeviceLogin(
            sessionId,
            accountNameRef.current.trim() || undefined,
            proxyOptionsRef.current,
          )
          if (r.status === 'completed') {
            stopDevicePolling()
            message.success(t('keys.chatgptDone'))
            setWizardOpen(false)
            setDeviceSession(null)
            setDeviceStatus('idle')
            refresh()
            return
          }
          if (r.status === 'expired') {
            stopDevicePolling()
            setDeviceStatus('expired')
            return
          }
          const nextSec = r.interval && r.interval >= 5 ? r.interval : delaySec
          setDeviceInterval(nextSec)
          schedulePoll(sessionId, nextSec)
        } catch (e) {
          stopDevicePolling()
          setDeviceStatus('idle')
          message.error((e as Error).message)
        }
      }, delaySec * 1000)
    },
    [refresh, stopDevicePolling, t],
  )

  const requestDeviceCode = async () => {
    stopDevicePolling()
    setWizardBusy(true)
    try {
      const sess = await startChatGPTDeviceLogin(buildProxyOptions())
      setDeviceSession(sess)
      const sec = sess.interval >= 5 ? sess.interval : 5
      setDeviceInterval(sec)
      setDeviceStatus('polling')
      schedulePoll(sess.sessionId, sec)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setWizardBusy(false)
    }
  }

  const switchChatGPTMode = async (mode: 'device' | 'callback') => {
    stopDevicePolling()
    setChatgptMode(mode)
    setDeviceStatus('idle')
    if (mode === 'callback' && !authUrl) {
      setWizardBusy(true)
      try {
        const r = await startChatGPTLogin()
        setAuthUrl(r.authUrl)
        setWizardStep(0)
      } catch (e) {
        message.error((e as Error).message)
      } finally {
        setWizardBusy(false)
      }
    }
  }

  const wizardContinue = async () => {
    let target = authUrl
    if (!target) {
      setWizardBusy(true)
      try {
        const r = await startChatGPTLogin()
        target = r.authUrl
        setAuthUrl(target)
      } catch (e) {
        message.error((e as Error).message)
        return
      } finally {
        setWizardBusy(false)
      }
    }
    window.open(target, '_blank', 'noopener')
    setWizardStep(1)
  }

  const wizardComplete = async () => {
    if (!callbackUrl.trim()) {
      message.warning(t('keys.chatgptCallback'))
      return
    }
    setWizardBusy(true)
    try {
      await completeChatGPTLogin(callbackUrl.trim(), accountName.trim() || undefined, buildProxyOptions())
      message.success(t('keys.chatgptDone'))
      closeChatGPTWizard()
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setWizardBusy(false)
    }
  }

  // ---------- Claude 向导 ----------

  const openClaudeWizard = async () => {
    loadProxies()
    setClaudeBusy(true)
    try {
      const r = await startClaudeLogin()
      setClaudeAuthUrl(r.authUrl)
      setClaudeAuthCode('')
      setClaudeName('')
      setClaudeStep(0)
      setClaudeOpen(true)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setClaudeBusy(false)
    }
  }

  const claudeContinue = () => {
    window.open(claudeAuthUrl, '_blank', 'noopener')
    setClaudeStep(1)
  }

  const claudeComplete = async () => {
    if (!claudeAuthCode.trim()) {
      message.warning(t('keys.claudeAuthCode'))
      return
    }
    setClaudeBusy(true)
    try {
      await completeClaudeLogin(claudeAuthCode.trim(), claudeName.trim() || undefined, buildProxyOptions())
      message.success(t('keys.claudeDone'))
      setClaudeOpen(false)
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setClaudeBusy(false)
    }
  }

  // ---------- 公共渲染 ----------

  const doRefreshKey = async (k: ApiKey) => {
    try {
      await refreshKey(k.id)
      message.success(t('keys.refreshSuccess'))
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  const isOAuth = (k: ApiKey) => k.kind === 'chatgpt' || k.kind === 'claude'
  const hasOAuth = keys.some(isOAuth)

  const renderProxyPicker = () => (
    <Form layout="vertical" style={{ marginBottom: 12 }}>
      <Form.Item label={t('keys.oauthProxy')} extra={<span className="form-hint">{t('keys.oauthProxyHint')}</span>} style={{ marginBottom: proxyMode === PROXY_CUSTOM ? 8 : 0 }}>
        <Select
          value={proxyMode}
          onChange={setProxyMode}
          options={[
            { value: PROXY_DIRECT, label: t('keys.oauthProxyDirect') },
            ...publicProxies.map((p) => ({
              value: String(p.id),
              label: p.note ? `${p.name}（${p.note}）` : p.name,
            })),
            { value: PROXY_CUSTOM, label: t('keys.oauthProxyCustom') },
          ]}
        />
      </Form.Item>
      {proxyMode === PROXY_CUSTOM && (
        <Input
          value={customProxyUrl}
          onChange={(e) => setCustomProxyUrl(e.target.value)}
          placeholder={t('keys.oauthProxyCustomPlaceholder')}
        />
      )}
    </Form>
  )

  return (
    <div>
      <div className="page-heading">
        <div><h2>{t('keys.title')}</h2><p>{t('keys.subtitle')}</p></div>
        <div className="page-actions">
          <Button onClick={openChatGPTWizard}>{t('keys.chatgptLogin')}</Button>
          <Button onClick={openClaudeWizard} loading={claudeBusy && !claudeOpen}>{t('keys.claudeLogin')}</Button>
          <Button type="primary" icon={<PlusOutlined />} onClick={openCreate}>{t('keys.create')}</Button>
        </div>
      </div>
      <Table<ApiKey>
        rowKey="id"
        loading={loading}
        dataSource={keys}
        scroll={{ x: 'max-content' }}
        pagination={{ hideOnSinglePage: true }}
        locale={{ emptyText: t('keys.empty') }}
        columns={[
          { title: t('common.name'), dataIndex: 'name' },
          {
            title: t('keys.kind'),
            width: 120,
            render: (_, k) =>
              k.kind === 'chatgpt' ? (
                <Tag color="geekblue">{t('keys.kindChatgpt')}{k.plan ? ` · ${k.plan}` : ''}</Tag>
              ) : k.kind === 'claude' ? (
                <Tag color="purple">{t('keys.kindClaude')}{k.plan ? ` · ${k.plan}` : ''}</Tag>
              ) : (
                <Tag>{t('keys.kindApi')}</Tag>
              ),
          },
          {
            title: t('keys.account'),
            width: 240,
            render: (_, k) =>
              isOAuth(k) ? (
                <Space size={4} wrap>
                  <Typography.Text code>{k.accountId || '—'}</Typography.Text>
                  {k.email && <Typography.Text type="secondary">{k.email}</Typography.Text>}
                  {k.expiresAt ? (
                    <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                      {k.expiresAt < Date.now() / 1000
                        ? t('keys.tokenStale')
                        : `${t('keys.expiresAt')} ${formatDateTime(k.expiresAt)}`}
                    </Typography.Text>
                  ) : null}
                </Space>
              ) : (
                <span className="text-tertiary">—</span>
              ),
          },
          { title: t('common.note'), dataIndex: 'note', ellipsis: true },
          {
            title: t('common.status'),
            dataIndex: 'status',
            width: 120,
            render: (s: number, k: ApiKey) =>
              k.cooldownUntil > Date.now() / 1000 ? (
                <Tag color="orange">{t('keys.cooldown')}</Tag>
              ) : s === 1 ? (
                <Tag color="green">{t('common.enabled')}</Tag>
              ) : (
                <Tag>{t('keys.statusDisabled')}</Tag>
              ),
          },
          {
            title: t('keys.lastError'),
            dataIndex: 'lastError',
            ellipsis: true,
            render: (v: string) => v || <span className="text-tertiary">—</span>,
          },
          { title: t('common.createdAt'), dataIndex: 'createdAt', width: 180, className: 'cell-time', render: (v: number | string) => formatDateTime(v) },
          {
            title: t('common.action'),
            fixed: 'right',
            width: hasOAuth ? 280 : 200,
            render: (_, k) => (
              <Space>
                <Button size="small" onClick={() => openEdit(k)} title={isOAuth(k) ? t('keys.chatgptNoEditValue') : undefined}>
                  {t('common.edit')}
                </Button>
                {isOAuth(k) && (
                  <Button size="small" icon={<SyncOutlined />} onClick={() => doRefreshKey(k)}>
                    {t('keys.refresh')}
                  </Button>
                )}
                <Button
                  size="small"
                  onClick={async () => {
                    try {
                      await updateKeyStatus(k.id, k.status === 1 ? 2 : 1)
                      message.success(k.status === 1 ? t('keys.disableSuccess') : t('keys.enableSuccess'))
                      refresh()
                    } catch (e) {
                      message.error((e as Error).message)
                    }
                  }}
                >
                  {k.status === 1 ? t('common.disabled') : t('common.enabled')}
                </Button>
                <Popconfirm
                  title={t('keys.confirmDelete')}
                  onConfirm={async () => {
                    await deleteKey(k.id)
                    message.success(t('common.deleted'))
                    refresh()
                  }}
                >
                  <Button size="small" danger>{t('common.delete')}</Button>
                </Popconfirm>
              </Space>
            ),
          },
        ]}
      />
      <Modal
        title={editing ? t('keys.edit') : t('keys.create')}
        open={modalOpen}
        onOk={submit}
        onCancel={() => setModalOpen(false)}
        destroyOnClose
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={t('common.name')} rules={[{ required: true, message: t('common.nameRequired') }]}>
            <Input placeholder={t('keys.namePlaceholder')} />
          </Form.Item>
          {!(editing && isOAuth(editing)) && (
            <Form.Item name="value" label={editing ? t('keys.valueKeep') : t('keys.value')} extra={<span className="form-hint">{t('keys.valueHint')}</span>}>
              <Input.Password placeholder="sk-..." />
            </Form.Item>
          )}
          {editing && isOAuth(editing) && <Alert type="info" showIcon message={t('keys.chatgptNoEditValue')} />}
          <Form.Item name="note" label={t('common.note')}>
            <Input.TextArea rows={2} />
          </Form.Item>
        </Form>
      </Modal>

      {/* ChatGPT 登录向导：默认设备码登录，保留回调链接模式备用 */}
      <Modal
        title={t('keys.chatgptWizardTitle')}
        open={wizardOpen}
        onCancel={closeChatGPTWizard}
        footer={
          chatgptMode === 'device'
            ? [
                <Button key="cancel" onClick={closeChatGPTWizard}>{t('common.cancel')}</Button>,
                <Button key="start" type="primary" loading={wizardBusy} onClick={requestDeviceCode}>
                  {deviceSession ? t('keys.chatgptDeviceRestart') : t('keys.chatgptDeviceStart')}
                </Button>,
              ]
            : wizardStep === 0
              ? [
                  <Button key="cancel" onClick={closeChatGPTWizard}>{t('common.cancel')}</Button>,
                  <Button key="next" type="primary" loading={wizardBusy} onClick={wizardContinue}>{t('keys.chatgptOpenAuth')}</Button>,
                ]
              : [
                  <Button key="back" onClick={() => setWizardStep(0)}>{t('common.back')}</Button>,
                  <Button key="ok" type="primary" loading={wizardBusy} onClick={wizardComplete}>{t('common.ok')}</Button>,
                ]
        }
        destroyOnClose
      >
        <Alert type="warning" showIcon message={t('keys.chatgptRisk')} style={{ marginBottom: 12 }} />
        <Segmented
          block
          value={chatgptMode}
          onChange={(v) => switchChatGPTMode(v as 'device' | 'callback')}
          options={[
            { value: 'device', label: t('keys.chatgptModeDevice') },
            { value: 'callback', label: t('keys.chatgptModeCallback') },
          ]}
          style={{ marginBottom: 14 }}
        />
        {renderProxyPicker()}

        {chatgptMode === 'device' ? (
          <div>
            <Typography.Paragraph type="secondary" style={{ marginBottom: 12 }}>
              {t('keys.chatgptDeviceHint')}
            </Typography.Paragraph>
            <Form layout="vertical">
              <Form.Item label={t('common.name')} htmlFor="chatgpt-device-name" style={{ marginBottom: 12 }}>
                <Input
                  id="chatgpt-device-name"
                  value={accountName}
                  onChange={(e) => setAccountName(e.target.value)}
                  placeholder={t('keys.chatgptName')}
                />
              </Form.Item>
            </Form>
            {deviceSession && (
              <div
                style={{
                  padding: 16,
                  borderRadius: 8,
                  border: '1px solid var(--ant-color-border, #d9d9d9)',
                  textAlign: 'center',
                }}
              >
                <Typography.Text type="secondary" style={{ display: 'block', marginBottom: 6 }}>
                  {t('keys.chatgptDeviceCodeLabel')}
                </Typography.Text>
                <Space align="center" size={12} style={{ marginBottom: 12 }}>
                  <Typography.Text
                    strong
                    code
                    style={{ fontSize: 24, letterSpacing: 3, padding: '4px 12px' }}
                  >
                    {deviceSession.userCode}
                  </Typography.Text>
                  <Button
                    icon={<CopyOutlined />}
                    onClick={() => {
                      void copyText(deviceSession.userCode).then((ok) => {
                        if (ok) message.success(t('keys.chatgptDeviceCopied'))
                      })
                    }}
                  >
                    {t('common.copy')}
                  </Button>
                </Space>
                <div style={{ marginBottom: 12 }}>
                  <Button
                    type="primary"
                    icon={<ExportOutlined />}
                    onClick={() => window.open(deviceSession.verificationUrl, '_blank', 'noopener')}
                  >
                    {t('keys.chatgptDeviceOpenVerify')}
                  </Button>
                </div>
                {deviceStatus === 'polling' && (
                  <Space size={8}>
                    <Spin size="small" />
                    <Typography.Text type="secondary">
                      {t('keys.chatgptDeviceWaiting').replace('{sec}', String(deviceInterval))}
                    </Typography.Text>
                  </Space>
                )}
                {deviceStatus === 'expired' && (
                  <Alert type="error" showIcon message={t('keys.chatgptDeviceExpired')} />
                )}
              </div>
            )}
          </div>
        ) : (
          <>
            <Steps
              size="small"
              current={wizardStep}
              items={[{ title: t('keys.chatgptStepAuth') }, { title: t('keys.chatgptStepPaste') }]}
              style={{ marginBottom: 16 }}
            />
            {wizardStep === 0 ? (
              <Typography.Paragraph type="secondary">{t('keys.chatgptStepAuthDesc')}</Typography.Paragraph>
            ) : (
              <Form layout="vertical">
                <Typography.Paragraph type="secondary">{t('keys.chatgptStepPasteDesc')}</Typography.Paragraph>
                <Form.Item label={t('keys.chatgptCallback')} htmlFor="chatgpt-callback" required>
                  <Input.TextArea
                    id="chatgpt-callback"
                    rows={3}
                    value={callbackUrl}
                    onChange={(e) => setCallbackUrl(e.target.value)}
                    placeholder={t('keys.chatgptCallbackPlaceholder')}
                  />
                </Form.Item>
                <Form.Item label={t('common.name')} htmlFor="chatgpt-name" style={{ marginBottom: 0 }}>
                  <Input
                    id="chatgpt-name"
                    value={accountName}
                    onChange={(e) => setAccountName(e.target.value)}
                    placeholder={t('keys.chatgptName')}
                  />
                </Form.Item>
              </Form>
            )}
          </>
        )}
      </Modal>

      {/* Claude 登录向导：官方远程授权码（无需 localhost 回调端口） */}
      <Modal
        title={t('keys.claudeWizardTitle')}
        open={claudeOpen}
        onCancel={() => setClaudeOpen(false)}
        footer={
          claudeStep === 0
            ? [
                <Button key="cancel" onClick={() => setClaudeOpen(false)}>{t('common.cancel')}</Button>,
                <Button key="next" type="primary" onClick={claudeContinue}>{t('keys.claudeOpenAuth')}</Button>,
              ]
            : [
                <Button key="back" onClick={() => setClaudeStep(0)}>{t('common.back')}</Button>,
                <Button key="ok" type="primary" loading={claudeBusy} onClick={claudeComplete}>{t('common.ok')}</Button>,
              ]
        }
        destroyOnClose
      >
        <Alert type="warning" showIcon message={t('keys.claudeRisk')} style={{ marginBottom: 12 }} />
        <Steps
          size="small"
          current={claudeStep}
          items={[{ title: t('keys.claudeStepAuth') }, { title: t('keys.claudeStepPaste') }]}
          style={{ marginBottom: 16 }}
        />
        {renderProxyPicker()}
        {claudeStep === 0 ? (
          <Typography.Paragraph type="secondary">{t('keys.claudeStepAuthDesc')}</Typography.Paragraph>
        ) : (
          <Form layout="vertical">
            <Typography.Paragraph type="secondary">{t('keys.claudeStepPasteDesc')}</Typography.Paragraph>
            <Form.Item label={t('keys.claudeAuthCode')} htmlFor="claude-auth-code" required>
              <Input.TextArea
                id="claude-auth-code"
                rows={3}
                value={claudeAuthCode}
                onChange={(e) => setClaudeAuthCode(e.target.value)}
                placeholder={t('keys.claudeAuthCodePlaceholder')}
              />
            </Form.Item>
            <Form.Item label={t('common.name')} htmlFor="claude-name" style={{ marginBottom: 0 }}>
              <Input
                id="claude-name"
                value={claudeName}
                onChange={(e) => setClaudeName(e.target.value)}
                placeholder={t('keys.claudeName')}
              />
            </Form.Item>
          </Form>
        )}
      </Modal>
    </div>
  )
}

export default KeysPage
