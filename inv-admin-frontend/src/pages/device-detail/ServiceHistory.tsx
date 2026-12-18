import { useQuery } from '@tanstack/react-query'
import { Card, Col, Descriptions, Row, Space, Table, Tag, Typography } from 'antd'
import { deviceApi } from '@/services/deviceApi'
import useTranslation from '@/hooks/useTranslation'
import useTimezoneStore from '@/stores/timezoneStore'
import { formatInTimezone } from '@/utils/timezone'
import QueryErrorAlert from '@/components/QueryErrorAlert'
import type { DeviceLinks, RtEnvelope } from './energyUtils'

interface Milestone {
  created_at: string
  event_type: string
  description?: string
  detail?: string
}
interface Upgrade { created_at: string; status: string; version: string }
interface Detail {
  device?: { sn?: string; model?: string; model_id?: number; bound_model?: string; reported_model?: string;
    firmware_esp?: string; firmware_arm?: string; firmware_bms?: string; firmware_dsp?: string }
  diagnostics?: DeviceLinks & {
    model_match?: boolean; reported_model?: string; factory_mac?: string; factory_available?: boolean;
    timeline?: Milestone[]; upgrades?: Upgrade[]
  }
}

const page = { pageSize: 5, hideOnSinglePage: true, showSizeChanger: false }
const display = (value: unknown, suffix = '') =>
  (typeof value === 'string' && value.trim()) || (typeof value === 'number' && Number.isFinite(value))
    ? String(value) + suffix : '—'

export default function ServiceHistory({ sn, live }: { sn: string; live?: RtEnvelope }) {
  const { t, hasTranslation } = useTranslation()
  const { timezone } = useTimezoneStore()
  const service = useQuery({
    queryKey: ['device-service-detail', sn],
    queryFn: async () => (await deviceApi.getServiceDetail(sn)).data.data as Detail,
    staleTime: 30_000,
  })
  const lifecycle = useQuery({
    queryKey: ['device-lifecycle', sn, 100],
    queryFn: async () => (await deviceApi.getLifecycleHistory(encodeURIComponent(sn), {
      page: 1, page_size: 100,
    })).data.data.items as Milestone[],
    staleTime: 30_000,
  })
  const record = service.data?.device
  const diag = service.data?.diagnostics
  const links = live?.diagnostics ?? diag
  const offline = live?.online === false || links?.board === 'offline'
  const summary = offline ? 'offline' : links?.state
  const timeline = [...(diag?.timeline ?? []), ...(lifecycle.data ?? [])]
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at))
  const firmware = [['ESP', record?.firmware_esp], ['ARM', record?.firmware_arm],
    ['DSP', record?.firmware_dsp], ['BMS', record?.firmware_bms]]
  const timestamp = (value?: string) => value && Number.isFinite(Date.parse(value))
    ? formatInTimezone(value, timezone, 'YYYY-MM-DD HH:mm:ss') : '—'
  const label = (value?: string) => value && hasTranslation('dev.diag.' + value)
    ? t('dev.diag.' + value) : value ?? t('dev.diag.unknown')
  const tag = (value?: string) => {
    const color = !value || value === 'unknown' ? 'default'
      : value === 'normal' || value === 'online' ? 'success' : value === 'offline' ? 'error' : 'warning'
    return <Tag color={color}>{label(value)}</Tag>
  }
  const mqtt = links?.mqtt_connected
  const reportedMac = links?.mac ?? diag?.mac
  const macMismatch = typeof reportedMac === 'string' && !!diag?.factory_mac &&
    reportedMac.replace(/[:-]/g, '').toUpperCase() !== diag.factory_mac.replace(/[:-]/g, '').toUpperCase()
  return (
    <Space direction="vertical" size={12} style={{ width: '100%', marginBottom: 16 }}>
      {service.error && <QueryErrorAlert error={service.error} onRetry={() => void service.refetch()} />}
      <Card size="small" title={t('dev.diag.state')} extra={tag(summary)} loading={service.isLoading}>
        <Descriptions size="small" column={{ xs: 1, sm: 2, lg: 3, xl: 4 }}>
          <Descriptions.Item label="SN">{sn}</Descriptions.Item>
          <Descriptions.Item label="MAC">
            {display(reportedMac)}
            {macMismatch && <Tag color="warning">{t('dev.diag.noFactoryMatch')}</Tag>}
          </Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.model')}>
            {record?.model_id === 0 ? t('dev.modelUnbound') : display(record?.bound_model ?? record?.model)}
          </Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.reported')}>
            {display(diag?.reported_model ?? record?.reported_model)}
            {diag?.model_match === false && <Tag color="warning">{t('dev.diag.mismatch')}</Tag>}
          </Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.board')}>{tag(offline ? 'offline' : links?.board)}</Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.inverter')}>{tag(offline ? 'unknown' : links?.inverter)}</Descriptions.Item>
          <Descriptions.Item label="BMS">{tag(offline ? 'unknown' : links?.bms)}</Descriptions.Item>
          <Descriptions.Item label="MQTT">{tag(offline ? 'offline'
            : mqtt === true || mqtt === 1 ? 'online' : mqtt === false || mqtt === 0 ? 'offline' : 'unknown')}</Descriptions.Item>
          <Descriptions.Item label="Wi-Fi">{display(links?.wifi_rssi, ' dBm')}</Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.uptime')}>{display(links?.uptime_sec, ' s')}</Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.reset')}>{display(links?.reset_reason)}</Descriptions.Item>
          <Descriptions.Item label={t('dev.diag.sample')}>{timestamp(links?.sample_time)}</Descriptions.Item>
          <Descriptions.Item label={t('dev.firmwareVersion')} span={4}>
            <Space wrap>{firmware.map(([chip, version]) => <Tag key={chip}>{chip} · {display(version)}</Tag>)}</Space>
          </Descriptions.Item>
        </Descriptions>
      </Card>
      <Row gutter={[12, 12]}>
        <Col xs={24} xl={14}>
          <Card size="small" title={t('dev.diag.timeline')}>
            {lifecycle.error && <QueryErrorAlert error={lifecycle.error} onRetry={() => void lifecycle.refetch()} />}
            {diag?.factory_available === false && <Typography.Text type="secondary">{t('dev.diag.factory')}</Typography.Text>}
            <Table size="small" rowKey="key" loading={service.isLoading || lifecycle.isLoading}
              pagination={page} scroll={{ x: 430 }}
              dataSource={timeline.map((item, key) => ({ ...item, key }))}
              columns={[
                { title: t('dev.diag.time'), width: 166, dataIndex: 'created_at', render: timestamp },
                { title: t('dev.diag.event'), width: 118, dataIndex: 'event_type', render: label },
                { title: t('dev.diag.detail'), render: (_, row) => display(row.detail ?? row.description) },
              ]} />
          </Card>
        </Col>
        <Col xs={24} xl={10}>
          <Card size="small" title={t('dev.diag.upgrades')}>
            <Table size="small" rowKey="key" pagination={page} loading={service.isLoading} scroll={{ x: 360 }}
              dataSource={(diag?.upgrades ?? []).map((item, key) => ({ ...item, key }))}
              columns={[
                { title: t('dev.diag.time'), width: 166, dataIndex: 'created_at', render: timestamp },
                { title: t('dev.firmwareVersion'), dataIndex: 'version' },
                { title: t('dev.diag.status'), dataIndex: 'status',
                  render: (status: string) => <Tag color={status === 'failed' ? 'error' : status === 'success' ? 'success' : 'default'}>
                    {hasTranslation('deviceDetail.diagnostics.status.' + status) ? t('deviceDetail.diagnostics.status.' + status) : status}
                  </Tag> },
              ]} />
          </Card>
        </Col>
      </Row>
    </Space>
  )
}
