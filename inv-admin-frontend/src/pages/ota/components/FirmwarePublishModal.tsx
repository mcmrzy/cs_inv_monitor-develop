import React, { useEffect, useMemo, useState } from 'react'
import { Alert, Button, Descriptions, Form, Input, Modal, Select, Slider, Tag } from 'antd'
import useTranslation from '@/hooks/useTranslation'
import useTimezoneStore from '@/stores/timezoneStore'
import { formatInTimezone } from '@/utils/timezone'
import type { Firmware, FirmwarePublishRequest } from '@/types'
import { firmwareModelLabel, firmwareModuleLabel, unifiedPanelScope } from '../firmwarePresentation'

const ROLLOUT_MARKS: Record<number, string> = {
  0: '0%',
  10: '10%',
  25: '25%',
  50: '50%',
  75: '75%',
  100: '100%',
}

interface FirmwarePublishModalProps {
  open: boolean
  firmware: Firmware | null
  confirmLoading?: boolean
  /** 同型号其它已发布固件，供选择回退目标 */
  publishedPeers?: Firmware[]
  onOk: (values: FirmwarePublishRequest) => void
  onCancel: () => void
}

/** 固件发布弹窗：范围 / 灰度 / 回退目标 */
const FirmwarePublishModal: React.FC<FirmwarePublishModalProps> = ({
  open,
  firmware,
  confirmLoading,
  publishedPeers = [],
  onOk,
  onCancel,
}) => {
  const { t } = useTranslation()
  const { timezone } = useTimezoneStore()
  const [scope, setScope] = useState<'all' | 'device'>('device')
  const [targets, setTargets] = useState('')
  const [rolloutPercent, setRolloutPercent] = useState(100)
  const [rollbackTo, setRollbackTo] = useState<number | null>(null)
  const [error, setError] = useState('')

  useEffect(() => {
    if (!open) return
    setScope(firmware?.release_status === 'published' && firmware.rollout_type !== 'device' ? 'all' : 'device')
    setTargets(firmware?.rollout_targets || '')
    setRolloutPercent(firmware?.release_status === 'draft' ? 100 : firmware?.rollout_percent ?? 100)
    setRollbackTo(
      firmware?.rollback_to_firmware_id != null && Number(firmware.rollback_to_firmware_id) > 0
        ? Number(firmware.rollback_to_firmware_id)
        : null,
    )
    setError('')
  }, [open, firmware])

  const peerOptions = useMemo(() => {
    if (!firmware) return []
    return publishedPeers
      .filter((fw) => Number(fw.id) !== Number(firmware.id)
        && (!fw.signature_state || fw.signature_state === 'verified')
        && fw.model === firmware.model && fw.target_chip === firmware.target_chip
        && fw.release_status === 'published' && (fw.rollout_percent ?? 100) === 100 && (fw.rollout_type ?? 'all') === 'all')
      .map((fw) => ({
        label: `${fw.version}${fw.published_at ? ` · ${formatInTimezone(fw.published_at, timezone, 'YYYY-MM-DD HH:mm')}` : ''}`,
        value: Number(fw.id),
      }))
  }, [publishedPeers, firmware, timezone])

  const allDevicesLabel = t(firmware?.model === unifiedPanelScope ? 'ota.publishScopeCVTE' : 'ota.publishScopeAll')
  const devices = [...new Set(targets.split(/[,，\s]+/).filter(Boolean))]
  const groups = publishedPeers.filter((peer) =>
    peer.id !== firmware?.id && peer.model === firmware?.model && peer.target_chip === firmware?.target_chip &&
    peer.release_status === 'published' && peer.rollout_type === 'device' && peer.rollout_targets)

  const handleOk = () => {
    if (rollbackTo != null && !peerOptions.some((p) => p.value === rollbackTo)) {
      setError(t('ota.rollbackTargetUnavailable'))
      return
    }
    if (scope === 'device' && !devices.length) {
      setError(t('ota.publishTargetsRequired'))
      return
    }
    setError('')
    onOk({
      rollout_percent: rolloutPercent,
      rollout_type: scope,
      rollout_targets: scope === 'device' ? devices.join(',') : '',
      rollback_to_firmware_id: rollbackTo,
    })
  }

  return (
    <Modal
      title={t('ota.publishConfigTitle')}
      open={open}
      onOk={handleOk}
      onCancel={onCancel}
      confirmLoading={confirmLoading}
      destroyOnClose
      width={560}
      okText={t('ota.publishFirmware')}
    >
      {firmware && (
        <>
          <Descriptions column={2} size="small" bordered style={{ marginBottom: 16 }}>
            <Descriptions.Item label={t('ota.model')}>{firmwareModelLabel(firmware.model, t)}</Descriptions.Item>
            <Descriptions.Item label={t('ota.module')}>{firmwareModuleLabel(firmware.target_chip, t)}</Descriptions.Item>
            <Descriptions.Item label={t('ota.subVersion')}>{firmware.version}</Descriptions.Item>
            <Descriptions.Item label={t('ota.uploadTime')}>
              {formatInTimezone(firmware.created_at, timezone, 'YYYY-MM-DD HH:mm:ss')}
            </Descriptions.Item>
          </Descriptions>
          {firmware.signature_state === 'pending' && (
            <Alert type="info" showIcon message={t('ota.signatureAutoHint')} style={{ marginBottom: 12 }} />
          )}
          {(firmware.signature_state === 'missing' || firmware.signature_state === 'invalid') && (
            <Alert type="warning" showIcon message={t('ota.signatureBlocked')} style={{ marginBottom: 12 }} />
          )}
          <Alert type="info" showIcon message={t('ota.publishConfigDesc')} style={{ marginBottom: 16 }} />
        </>
      )}
      <Form layout="vertical">
        <Form.Item label={t('ota.publishScope')} required>
          <Select
            value={scope}
            onChange={(v) => setScope(v as 'all' | 'device')}
            options={[
              { label: allDevicesLabel, value: 'all' },
              { label: t('ota.publishScopeDevice'), value: 'device' },
            ]}
          />
        </Form.Item>
        {scope === 'device' && (
          <Form.Item label={t('ota.publishTargets')} required>
            {groups.length > 0 && <div>
              {t('ota.reuseTestGroup')}
              {groups.map((peer) => <Button key={peer.id} type="link" size="small"
                onClick={() => setTargets(peer.rollout_targets || '')}>{peer.version}</Button>)}
            </div>}
            <Input.TextArea
              rows={3}
              value={targets}
              onChange={(e) => setTargets(e.target.value)}
              placeholder={t('ota.publishTargetsPlaceholder')}
            />
          </Form.Item>
        )}
        <Form.Item label={t('ota.rolloutPercentLabel')}>
          <Slider min={0} max={100} value={rolloutPercent} onChange={setRolloutPercent} marks={ROLLOUT_MARKS} />
          <div style={{ color: '#999', fontSize: 12 }}>{t('ota.firmwareScopeHint')}</div>
        </Form.Item>
        <Form.Item label={t('ota.publishRollbackTo')}>
          <Select
            allowClear
            placeholder={t('ota.noPublishedFirmware')}
            value={rollbackTo ?? undefined}
            onChange={(v) => setRollbackTo(v == null ? null : Number(v))}
            options={peerOptions}
          />
          <div style={{ color: '#999', fontSize: 12, marginTop: 4 }}>{t('ota.publishRollbackHint')}</div>
        </Form.Item>
      </Form>
      {error && <Alert type="error" showIcon message={error} style={{ marginBottom: 8 }} />}
      <div style={{ textAlign: 'right' }}>
        <Tag color="blue">{scope === 'all' ? allDevicesLabel : t('ota.publishScopeDevice')}</Tag>
        {scope === 'device' && <Tag>{t('ota.selectedCount', { count: devices.length })}</Tag>}
        <Tag color="geekblue">{rolloutPercent ? rolloutPercent + '%' : t('ota.paused')}</Tag>
      </div>
    </Modal>
  )
}

export default FirmwarePublishModal
