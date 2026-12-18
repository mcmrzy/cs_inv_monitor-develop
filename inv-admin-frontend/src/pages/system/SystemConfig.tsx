import { useState, useEffect, useMemo } from 'react'
import {
  Card,
  Form,
  Input,
  Button,
  List,
  Modal,
  Typography,
  App,
  Popconfirm,
  Empty,
  Tabs,
  Table,
  Switch,
  Drawer,
  Tag,
  Alert,
  Select,
  Space,
} from 'antd'
import {
  PlusOutlined,
  EditOutlined,
  DeleteOutlined,
  SaveOutlined,
  NotificationOutlined,
  MailOutlined,
  SendOutlined,
} from '@ant-design/icons'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import api from '@/services/api'
import { emailApi } from '@/services/emailApi'
import type { EmailTemplate } from '@/services/emailApi'
import useTranslation from '@/hooks/useTranslation'
import useAuthStore from '@/stores/authStore'
import QueryErrorAlert from '@/components/QueryErrorAlert'

const { Title, Text } = Typography
const { TextArea } = Input

type Migration = {
  revision: number
  scope: 'panel' | 'app'
  api_base_url?: string
  mqtt_host?: string
  mqtt_port?: number
  app_percent?: number
  paused_at?: string
  targets?: { sn: string; status: string }[]
}

function EndpointMigrationsPanel() {
  const { message } = App.useApp()
  const queryClient = useQueryClient()
  const [scope, setScope] = useState<'panel' | 'app'>('panel')
  const [address, setAddress] = useState('')
  const [port, setPort] = useState('8883')
  const [appPercent, setAppPercent] = useState('5')
  const [targets, setTargets] = useState('')
  const key = ['endpoint-migrations']
  const list = useQuery({
    queryKey: key,
    queryFn: async () => (await api.get('/admin/endpoint-migrations')).data.data as Migration[],
    refetchInterval: 10000,
  })
  const mutate = useMutation({
    mutationFn: (request: { path?: string; body?: object }) =>
      api.post('/admin/endpoint-migrations' + (request.path ?? ''), request.body),
    onSuccess: () => { void queryClient.invalidateQueries({ queryKey: key }); void message.success('操作已提交') },
    onError: (error) => { void message.error(error.message) },
  })
  const create = () => {
    mutate.mutate({ body: scope === 'app'
      ? { scope, api_base_url: address.trim(), publish_app: true, app_percent: Number(appPercent) }
      : { scope, mqtt_host: address.trim(), mqtt_port: Number(port), targets: targets.trim().split(/[\s,，]+/).filter(Boolean) } })
  }
  return (
    <Card title="客户端域名迁移">
      <Form layout="vertical">
        <Form.Item label="客户端">
          <Select value={scope} options={[{ value: 'panel', label: '面板 MQTT' }, { value: 'app', label: 'App API' }]}
            onChange={(value) => { setScope(value); setAddress('') }} />
        </Form.Item>
        <Form.Item label={scope === 'panel' ? 'MQTT 主机名' : 'HTTPS API 地址'}>
          <Input value={address} onChange={(event) => setAddress(event.target.value)}
            placeholder={scope === 'panel' ? 'mqtt.my123.fun' : 'https://api.my123.fun/api/v1'} />
        </Form.Item>
        {scope === 'panel' ? <>
          <Form.Item label="TLS 端口"><Input value={port} onChange={(event) => setPort(event.target.value)} /></Form.Item>
          <Form.Item label="试点设备序列号"><TextArea value={targets} onChange={(event) => setTargets(event.target.value)} rows={3} /></Form.Item>
        </> : <Form.Item label="App 灰度比例（%）">
          <Input type="number" min={1} max={100} value={appPercent} onChange={(event) => setAppPercent(event.target.value)} />
        </Form.Item>}
        <Popconfirm title={scope === 'app' ? `向 ${appPercent}% 的支持迁移 App 发布此地址？` : '为指定设备创建迁移批次？'} onConfirm={create}>
          <Button type="primary" disabled={!address.trim() || (scope === 'panel' && !targets.trim())} loading={mutate.isPending}>
            {scope === 'app' ? '发布 App 迁移' : '创建面板批次'}
          </Button>
        </Popconfirm>
      </Form>
      {list.isError && <Alert type="error" message="迁移记录加载失败" />}
      <Table<Migration> rowKey="revision" dataSource={list.data ?? []} loading={list.isLoading} pagination={false}
        columns={[
          { title: '版本', dataIndex: 'revision' },
          { title: '新地址', render: (_, row) => row.api_base_url ?? `${row.mqtt_host}:${row.mqtt_port}` },
          { title: 'App 灰度', render: (_, row) => row.app_percent ? `${row.app_percent}%` : '—' },
          { title: '设备回执', render: (_, row) => (
            <Space direction="vertical">
              {row.targets?.map((target) => (
                <Space key={target.sn}>
                  <Text code>{target.sn}</Text><Tag>{target.status}</Tag>
                  {!row.paused_at && (target.status === 'pending' || target.status === 'received') &&
                    <Button size="small" disabled={mutate.isPending}
                      onClick={() => mutate.mutate({ path: `/${row.revision}/send/${encodeURIComponent(target.sn)}` })}>MQTT 下发</Button>}
                </Space>
              ))}
            </Space>
          ) },
          { title: '操作', render: (_, row) => row.paused_at ? '已暂停' :
            <Popconfirm title="暂停此批次继续下发？" onConfirm={() => mutate.mutate({ path: `/${row.revision}/pause` })}>
              <Button size="small" disabled={mutate.isPending}>暂停</Button>
            </Popconfirm> },
        ]} />
    </Card>
  )
}

interface FaqItem {
  q: string
  a: string
}

interface HelpCenterConfig {
  docs: {
    device: string
    app: string
    system: string
  }
  phone: string
  faqs: FaqItem[]
}

/** 预览信封：与后端统一品牌信封风格一致（仅用于管理后台预览展示） */
function buildPreviewHtml(subject: string, contentBlock: string): string {
  return `<!DOCTYPE html>
<html lang="zh-CN">
<head><meta charset="UTF-8"><title>${subject || ''}</title></head>
<body style="margin:0;padding:0;background-color:#F0F4FA;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="background-color:#F0F4FA;">
<tr><td align="center" style="padding:24px 12px;">
<table role="presentation" width="600" cellpadding="0" cellspacing="0" border="0" style="max-width:600px;width:100%;font-family:'PingFang SC','Microsoft YaHei',-apple-system,'Segoe UI',Roboto,Arial,sans-serif;">
<tr><td style="background-color:#1677ff;background-image:linear-gradient(135deg,#1677ff 0%,#00D4FF 100%);border-radius:16px 16px 0 0;padding:22px 28px;">
  <span style="color:#ffffff;font-size:20px;font-weight:700;">&#9728;&#65039; CSERGY</span>
  <span style="color:#E6F7FF;font-size:12px;float:right;">预览仅供示意 / Preview only</span>
</td></tr>
<tr><td style="background-color:#ffffff;padding:28px;">
  ${contentBlock || ''}
</td></tr>
<tr><td style="background-color:#ffffff;border-radius:0 0 16px 16px;padding:16px 28px;border-top:1px solid #EEF1F6;">
  <span style="font-size:12px;color:#B0B8C4;">© CSERGY · 光伏逆变器监控平台（此邮件由系统自动发出，请勿直接回复）</span>
</td></tr>
</table>
</td></tr>
</table>
</body>
</html>`
}

/** 帮助文档配置面板（原有能力） */
const HelpDocsPanel: React.FC = () => {
  const { message } = App.useApp()
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [form] = Form.useForm()
  const [faqForm] = Form.useForm()
  const [faqModalOpen, setFaqModalOpen] = useState(false)
  const [editingFaqIndex, setEditingFaqIndex] = useState<number | null>(null)
  const [faqs, setFaqs] = useState<FaqItem[]>([])
  const [dirty, setDirty] = useState(false)

  // 获取配置（后端返回所有配置的map，需提取help_center字段）
  const { data: config, error, refetch } = useQuery({
    queryKey: ['system-config', 'help-center'],
    queryFn: () => api.get('/admin/system-config').then((res) => {
      const allConfigs = res.data?.data as Record<string, unknown>
      return (allConfigs?.help_center || {}) as HelpCenterConfig
    }),
  })

  // 保存配置（后端期望map格式：{ help_center: {...} }）
  const saveMutation = useMutation({
    mutationFn: (data: HelpCenterConfig) => api.patch('/admin/system-config', { help_center: data }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['system-config'] })
      if (queryClient.getQueryState(['system-config', 'help-center'])?.status === 'success') setDirty(false)
      message.success(t('system.saveSuccess'))
    },
    onError: () => {
      message.error(t('system.saveFailed'))
    },
  })

  // 初始化表单
  useEffect(() => {
    if (config && !dirty) {
      form.setFieldsValue({
        phone: config.phone,
        deviceDoc: config.docs?.device || '',
        appDoc: config.docs?.app || '',
        systemDoc: config.docs?.system || '',
      })
      setFaqs(config.faqs || [])
    }
  }, [config, form, dirty])

  if (error) {
    return <QueryErrorAlert error={error} onRetry={() => refetch()} />
  }

  // 保存所有配置
  const handleSave = async () => {
    try {
      const values = await form.validateFields()
      const data: HelpCenterConfig = {
        docs: {
          device: values.deviceDoc,
          app: values.appDoc,
          system: values.systemDoc,
        },
        phone: values.phone,
        faqs: faqs,
      }
      saveMutation.mutate(data)
    } catch {
      // validation failed
    }
  }

  // 添加/编辑 FAQ
  const handleFaqOk = async () => {
    try {
      const values = await faqForm.validateFields()
      const newFaq: FaqItem = { q: values.question, a: values.answer }

      if (editingFaqIndex !== null) {
        const newFaqs = [...faqs]
        newFaqs[editingFaqIndex] = newFaq
        setFaqs(newFaqs)
      } else {
        setFaqs([...faqs, newFaq])
      }
      setDirty(true)

      setFaqModalOpen(false)
      setEditingFaqIndex(null)
      faqForm.resetFields()
    } catch {
      // validation failed
    }
  }

  // 删除 FAQ
  const handleDeleteFaq = (index: number) => {
    setFaqs(faqs.filter((_, i) => i !== index))
    setDirty(true)
  }

  // 编辑 FAQ
  const handleEditFaq = (index: number) => {
    setDirty(true)
    setEditingFaqIndex(index)
    faqForm.setFieldsValue({
      question: faqs[index].q,
      answer: faqs[index].a,
    })
    setFaqModalOpen(true)
  }

  // 添加 FAQ
  const handleAddFaq = () => {
    setDirty(true)
    setEditingFaqIndex(null)
    faqForm.resetFields()
    setFaqModalOpen(true)
  }

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 16 }}>
        <Button type="primary" icon={<SaveOutlined />} onClick={handleSave} loading={saveMutation.isPending}>
          {t('common.save')}
        </Button>
      </div>

      <Card title={t('system.helpCenterConfig')} bordered={false} style={{ marginBottom: 16 }}>
        <Form form={form} layout="vertical" onValuesChange={() => setDirty(true)}>
          <Form.Item name="phone" label={t('system.phone')} rules={[{ required: true }]}>
            <Input placeholder={t('system.phonePlaceholder')} />
          </Form.Item>

          <Title level={5} style={{ marginBottom: 16 }}>{t('system.docs')}</Title>

          <Form.Item name="deviceDoc" label={t('system.deviceDoc')}>
            <Input placeholder={t('system.deviceDocPlaceholder')} />
          </Form.Item>

          <Form.Item name="appDoc" label={t('system.appDoc')}>
            <Input placeholder={t('system.appDocPlaceholder')} />
          </Form.Item>

          <Form.Item name="systemDoc" label={t('system.systemDoc')}>
            <Input placeholder={t('system.systemDocPlaceholder')} />
          </Form.Item>
        </Form>
      </Card>

      <Card
        title={t('system.faqs')}
        bordered={false}
        extra={
          <Button type="primary" icon={<PlusOutlined />} onClick={handleAddFaq}>
            {t('system.addFaq')}
          </Button>
        }
      >
        {faqs.length > 0 ? (
          <List
            dataSource={faqs}
            renderItem={(item, index) => (
              <List.Item
                actions={[
                  <Button key="edit" type="link" icon={<EditOutlined />} onClick={() => handleEditFaq(index)}>
                    {t('common.edit')}
                  </Button>,
                  <Popconfirm
                    key="delete"
                    title={t('system.faqDeleteConfirm')}
                    onConfirm={() => handleDeleteFaq(index)}
                    okText={t('common.confirm')}
                    cancelText={t('common.cancel')}
                  >
                    <Button type="link" danger icon={<DeleteOutlined />}>
                      {t('common.delete')}
                    </Button>
                  </Popconfirm>,
                ]}
              >
                <List.Item.Meta
                  title={<Text strong>{item.q}</Text>}
                  description={<Text type="secondary">{item.a}</Text>}
                />
              </List.Item>
            )}
          />
        ) : (
          <Empty description={t('system.noData')} />
        )}
      </Card>

      <Modal
        title={editingFaqIndex !== null ? t('system.editFaq') : t('system.addFaq')}
        open={faqModalOpen}
        onOk={handleFaqOk}
        onCancel={() => {
          setFaqModalOpen(false)
          setEditingFaqIndex(null)
          faqForm.resetFields()
        }}
        destroyOnClose
      >
        <Form form={faqForm} layout="vertical">
          <Form.Item name="question" label={t('system.faqQuestion')} rules={[{ required: true }]}>
            <Input placeholder={t('system.faqQuestionPlaceholder')} />
          </Form.Item>
          <Form.Item name="answer" label={t('system.faqAnswer')} rules={[{ required: true }]}>
            <TextArea rows={4} placeholder={t('system.faqAnswerPlaceholder')} />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  )
}

/** 邮件模板配置面板：模板列表 + 编辑（实时预览）+ 测试邮件 */
const EmailTemplatesPanel: React.FC = () => {
  const { message } = App.useApp()
  const { t } = useTranslation()
  const queryClient = useQueryClient()

  const [drawerOpen, setDrawerOpen] = useState(false)
  const [editing, setEditing] = useState<EmailTemplate | null>(null)
  const [editSubject, setEditSubject] = useState('')
  const [editBody, setEditBody] = useState('')
  const [testRecipient, setTestRecipient] = useState('')

  const { data: templates, isLoading, error, refetch } = useQuery({
    queryKey: ['email-templates'],
    queryFn: () => emailApi.listTemplates().then((res) => (res.data?.data ?? []) as EmailTemplate[]),
  })

  const invalidate = () => queryClient.invalidateQueries({ queryKey: ['email-templates'] })

  // 保存模板编辑
  const saveMutation = useMutation({
    mutationFn: (payload: { key: string; subject: string; html_body: string; enabled: boolean }) =>
      emailApi.updateTemplate(payload.key, {
        subject: payload.subject,
        html_body: payload.html_body,
        enabled: payload.enabled,
      }),
    onSuccess: () => {
      message.success(t('system.emailSaveSuccess'))
      setDrawerOpen(false)
      setEditing(null)
      invalidate()
    },
    onError: (err: Error) => {
      message.error(`${t('system.emailSaveFailed')}: ${err.message}`)
    },
  })

  // 切换启用状态
  const toggleMutation = useMutation({
    mutationFn: (tpl: EmailTemplate) =>
      emailApi.updateTemplate(tpl.template_key, {
        subject: tpl.subject,
        html_body: tpl.html_body,
        enabled: !tpl.enabled,
      }),
    onSuccess: invalidate,
    onError: (err: Error) => {
      message.error(`${t('system.emailSaveFailed')}: ${err.message}`)
    },
  })

  // 发送测试邮件
  const testMutation = useMutation({
    mutationFn: (email: string) => emailApi.sendTestEmail(email),
    onSuccess: () => {
      message.success(t('system.emailTestSuccess'))
    },
    onError: (err: Error) => {
      message.error(`${t('system.emailTestFailed')}: ${err.message}`)
    },
  })

  const openEditor = (tpl: EmailTemplate) => {
    setEditing(tpl)
    setEditSubject(tpl.subject)
    setEditBody(tpl.html_body)
    setDrawerOpen(true)
  }

  const previewHtml = useMemo(() => buildPreviewHtml(editSubject, editBody), [editSubject, editBody])

  const tplName = (key: string) => t(`system.emailTpl.${key}`)

  const columns: ColumnsType<EmailTemplate> = [
    {
      title: t('system.emailTemplateType'),
      dataIndex: 'template_key',
      key: 'template_key',
      width: 240,
      render: (key: string) => (
        <div>
          <Tag color="blue">{tplName(key)}</Tag>
          <div style={{ marginTop: 4 }}>
            <Text type="secondary" style={{ fontSize: 12 }}>{key}</Text>
          </div>
        </div>
      ),
    },
    {
      title: t('system.emailSubject'),
      dataIndex: 'subject',
      key: 'subject',
      ellipsis: true,
    },
    {
      title: t('system.emailEnabled'),
      dataIndex: 'enabled',
      key: 'enabled',
      width: 90,
      render: (_: boolean, record: EmailTemplate) => (
        <Switch
          checked={record.enabled}
          loading={toggleMutation.isPending}
          onChange={() => toggleMutation.mutate(record)}
        />
      ),
    },
    {
      title: t('system.emailUpdatedAt'),
      dataIndex: 'updated_at',
      key: 'updated_at',
      width: 170,
      render: (v: string) => <Text type="secondary">{v}</Text>,
    },
    {
      title: t('system.actions'),
      key: 'actions',
      width: 110,
      render: (_: unknown, record: EmailTemplate) => (
        <Button type="link" icon={<EditOutlined />} onClick={() => openEditor(record)}>
          {t('common.edit')}
        </Button>
      ),
    },
  ]

  if (error) {
    return <QueryErrorAlert error={error} onRetry={() => refetch()} />
  }

  return (
    <div>
      <Card title={t('system.emailTemplateList')} bordered={false} style={{ marginBottom: 16 }}>
        <Table<EmailTemplate>
          rowKey="template_key"
          columns={columns}
          dataSource={templates ?? []}
          loading={isLoading}
          pagination={false}
        />
      </Card>

      <Card title={t('system.emailTestTitle')} bordered={false}>
        <Text type="secondary" style={{ display: 'block', marginBottom: 12 }}>
          {t('system.emailTestHint')}
        </Text>
        <Space.Compact style={{ width: '100%', maxWidth: 520 }}>
          <Input
            value={testRecipient}
            onChange={(e) => setTestRecipient(e.target.value)}
            placeholder={t('system.emailTestRecipientPlaceholder')}
            onPressEnter={() => testRecipient && testMutation.mutate(testRecipient)}
          />
          <Button
            type="primary"
            icon={<SendOutlined />}
            loading={testMutation.isPending}
            disabled={!testRecipient}
            onClick={() => testMutation.mutate(testRecipient)}
          >
            {t('system.emailTestSend')}
          </Button>
        </Space.Compact>
      </Card>

      <Drawer
        title={
          <span>
            <MailOutlined style={{ marginRight: 8 }} />
            {t('system.emailEditTemplate')}
            {editing ? `：${tplName(editing.template_key)}` : ''}
          </span>
        }
        width={820}
        open={drawerOpen}
        onClose={() => {
          setDrawerOpen(false)
          setEditing(null)
        }}
        destroyOnClose
        extra={
          <Button
            type="primary"
            icon={<SaveOutlined />}
            loading={saveMutation.isPending}
            disabled={!editing}
            onClick={() =>
              editing &&
              saveMutation.mutate({
                key: editing.template_key,
                subject: editSubject,
                html_body: editBody,
                enabled: editing.enabled,
              })
            }
          >
            {t('common.save')}
          </Button>
        }
      >
        <Form layout="vertical">
          <Form.Item label={t('system.emailSubject')} required>
            <Input value={editSubject} onChange={(e) => setEditSubject(e.target.value)} />
          </Form.Item>
          <Form.Item label={t('system.emailHtmlBody')} required>
            <Alert type="info" showIcon message={t('system.emailVarsHint')} style={{ marginBottom: 8 }} />
            <TextArea
              value={editBody}
              onChange={(e) => setEditBody(e.target.value)}
              autoSize={{ minRows: 12, maxRows: 24 }}
              style={{ fontFamily: 'Consolas, Menlo, monospace', fontSize: 12 }}
            />
          </Form.Item>
          <Form.Item label={t('system.emailPreview')}>
            <iframe
              title="email-template-preview"
              srcDoc={previewHtml}
              sandbox=""
              style={{ width: '100%', height: 420, border: '1px solid #f0f0f0', borderRadius: 8, background: '#F0F4FA' }}
            />
          </Form.Item>
        </Form>
      </Drawer>
    </div>
  )
}

/** 系统公告推送面板：向全部用户/指定用户/指定电站推送公告（走极光推送 + 通知中心） */
const NotificationsPanel: React.FC = () => {
  const { message } = App.useApp()
  const { t } = useTranslation()
  const [form] = Form.useForm()
  const targetType = Form.useWatch('target_type', form)
  const isSystemAdmin = useAuthStore((s) => s.user?.isSystemAdmin ?? false)

  const sendMutation = useMutation({
    mutationFn: (payload: { title: string; content: string; target: string }) =>
      api.post('/admin/push-announcement', payload),
    onSuccess: () => {
      message.success(t('system.announcementSendSuccess'))
      form.resetFields(['title', 'content', 'target_id'])
    },
    onError: (err: Error) => {
      message.error(`${t('system.announcementSendFailed')}: ${err.message}`)
    },
  })

  const handleSend = async () => {
    try {
      const values = await form.validateFields()
      const target = values.target_type === 'all' ? 'all' : `${values.target_type}_${values.target_id}`
      sendMutation.mutate({ title: values.title, content: values.content, target })
    } catch {
      // validation failed
    }
  }

  return (
    <div>
      <Card title={t('system.announcementTitle')} bordered={false}>
        <Alert type="info" showIcon message={t('system.announcementHint')} style={{ marginBottom: 16 }} />
        <Form form={form} layout="vertical" initialValues={{ target_type: 'all' }}>
          <Form.Item name="target_type" label={t('system.announcementTarget')} rules={[{ required: true }]}>
            <Select
              options={[
                ...(isSystemAdmin ? [{ value: 'all', label: t('system.announcementTargetAll') }] : []),
                { value: 'user', label: t('system.announcementTargetUser') },
                { value: 'station', label: t('system.announcementTargetStation') },
              ]}
            />
          </Form.Item>
          {targetType && targetType !== 'all' && (
            <Form.Item
              name="target_id"
              label={t('system.announcementTargetId')}
              rules={[
                { required: true, message: t('system.announcementTargetIdRequired') },
                { pattern: /^[1-9]\d*$/, message: t('system.announcementTargetIdNumeric') },
              ]}
            >
              <Input placeholder={t(`system.announcementTargetIdPlaceholder.${targetType}`)} />
            </Form.Item>
          )}
          <Form.Item
            name="title"
            label={t('system.announcementTitleLabel')}
            rules={[{ required: true, max: 200, whitespace: true }]}
          >
            <Input placeholder={t('system.announcementTitlePlaceholder')} maxLength={200} showCount />
          </Form.Item>
          <Form.Item
            name="content"
            label={t('system.announcementContent')}
            rules={[{ required: true, max: 10000, whitespace: true }]}
          >
            <TextArea rows={6} maxLength={10000} showCount placeholder={t('system.announcementContentPlaceholder')} />
          </Form.Item>
          <Button type="primary" icon={<SendOutlined />} loading={sendMutation.isPending} onClick={handleSend}>
            {t('system.announcementSend')}
          </Button>
        </Form>
      </Card>
    </div>
  )
}

/** 域名配置面板：下载域 / Web 前端域，后端统一下发给 App 与下载页 */
const DomainsPanel: React.FC = () => {
  const { message } = App.useApp()
  const { t } = useTranslation()
  const queryClient = useQueryClient()
  const [form] = Form.useForm()
  const [dirty, setDirty] = useState(false)

  const { data, error, refetch } = useQuery({
    queryKey: ['system-config', 'domains'],
    queryFn: () => api.get('/admin/system-config').then((res) => {
      const allConfigs = res.data?.data as Record<string, unknown>
      return (allConfigs?.domains || {}) as { download_base_url?: string; frontend_base_url?: string }
    }),
  })

  const saveMutation = useMutation({
    mutationFn: (data: { download_base_url: string; frontend_base_url: string }) =>
      api.patch('/admin/system-config', {
        domains: {
          download_base_url: data.download_base_url?.trim() || '',
          frontend_base_url: data.frontend_base_url?.trim() || '',
        },
      }),
    onSuccess: async () => {
      await queryClient.invalidateQueries({ queryKey: ['system-config'] })
      if (queryClient.getQueryState(['system-config', 'domains'])?.status === 'success') setDirty(false)
      message.success(t('system.domainsSaveSuccess'))
    },
    onError: (err: Error) => {
      message.error(`${t('system.domainsSaveFailed')}: ${err.message}`)
    },
  })

  useEffect(() => {
    if (data && !dirty) {
      form.setFieldsValue({
        download_base_url: data.download_base_url || '',
        frontend_base_url: data.frontend_base_url || '',
      })
    }
  }, [data, form, dirty])

  if (error) {
    return <QueryErrorAlert error={error} onRetry={() => refetch()} />
  }

  const handleSave = async () => {
    try {
      const values = await form.validateFields()
      saveMutation.mutate(values)
    } catch {
      // validation failed
    }
  }

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 16 }}>
        <Button type="primary" icon={<SaveOutlined />} onClick={handleSave} loading={saveMutation.isPending}>
          {t('common.save')}
        </Button>
      </div>

      <Card title={t('system.domainsConfig')} bordered={false}>
        <Alert type="info" showIcon message={t('system.domainsHint')} style={{ marginBottom: 16 }} />
        <Form form={form} layout="vertical" onValuesChange={() => setDirty(true)}>
          <Form.Item
            name="download_base_url"
            label={t('system.domainsDownload')}
            rules={[{ pattern: /^https?:\/\//, message: t('system.domainsMustBeHttp') }]}
          >
            <Input placeholder={t('system.domainsDownloadPlaceholder')} allowClear />
          </Form.Item>
          <Form.Item
            name="frontend_base_url"
            label={t('system.domainsFrontend')}
            rules={[{ pattern: /^https?:\/\//, message: t('system.domainsMustBeHttp') }]}
          >
            <Input placeholder={t('system.domainsFrontendPlaceholder')} allowClear />
          </Form.Item>
        </Form>
      </Card>
    </div>
  )
}

const SystemConfigPage: React.FC = () => {
  const { t } = useTranslation()

  return (
    <div>
      <Title level={4} style={{ marginBottom: 16 }}>
        <NotificationOutlined style={{ marginRight: 8 }} />
        {t('system.systemConfig')}
      </Title>

      <Tabs
        defaultActiveKey="notifications"
        items={[
          { key: 'notifications', label: t('system.tabNotifications'), children: <NotificationsPanel /> },
          { key: 'domains', label: t('system.tabDomains'), children: <DomainsPanel /> },
          { key: 'endpointMigrations', label: '客户端域名迁移', children: <EndpointMigrationsPanel /> },
          { key: 'helpDocs', label: t('system.tabHelpDocs'), children: <HelpDocsPanel /> },
          { key: 'emailTemplates', label: t('system.tabEmailTemplates'), children: <EmailTemplatesPanel /> },
        ]}
      />
    </div>
  )
}

export default SystemConfigPage
