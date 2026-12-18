import { useEffect, useRef, useState } from 'react'
import { Alert, Button, Modal, Select, Space, Typography } from 'antd'
import useTranslation from '@/hooks/useTranslation'
import BatchResults, { type BatchResultRow } from '@/components/BatchResults'
import { canCheckReceipt, checkReceipts, sendBatches } from '../batchControl'

interface Props {
  sns: string[]
  onClose: (sent: boolean) => void
}

export default function BatchControlModal({ sns, onClose }: Props) {
  const { t } = useTranslation()
  const [command, setCommand] = useState('query_status')
  const [rows, setRows] = useState<BatchResultRow[]>([])
  const [busy, setBusy] = useState<'sending' | 'checking' | null>(null)
  const execution = useRef<AbortController | null>(null)
  useEffect(() => () => execution.current?.abort(), [])
  const action = command === 'restart' ? t('dev.restartDevice') : t('dev.queryStatus')
  const run = async (targets: string[] = []) => {
    if (execution.current) return
    const controller = new AbortController()
    execution.current = controller
    const { signal } = controller
    let current = rows
    try {
      if (targets.length) {
        setBusy('sending')
        const bySn = new Map(rows.map((row) => [row.sn, row]))
        for (const sn of targets) bySn.set(sn, { sn, action, state: 'pending' })
        const apply = (received: BatchResultRow[]) => {
          if (signal.aborted) return
          for (const row of received) bySn.set(row.sn, row)
          current = [...bySn.values()]
          setRows(current)
        }
        apply([])
        apply(await sendBatches(targets, command, action, signal, apply))
      }
      if (signal.aborted) return
      setBusy('checking')
      const updated = await checkReceipts(current, signal)
      if (!signal.aborted) setRows(updated)
    } finally {
      execution.current = null
      if (!signal.aborted) setBusy(null)
    }
  }
  const started = rows.length > 0
  const close = () => { if (busy !== 'sending') onClose(started) }
  return (
    <Modal open title={t('dev.batchControlTitle')} onCancel={close} width={started ? 940 : 560}
      maskClosable={false} closable={busy !== 'sending'} keyboard={busy !== 'sending'}
      footer={started ? [
        <Button key="check" disabled={!!busy || !rows.some(canCheckReceipt)} loading={busy === 'checking'}
          onClick={() => void run()}>{t('dev.refreshResults')}</Button>,
        <Button key="close" type="primary" disabled={busy === 'sending'} onClick={close}>{t('common.close')}</Button>,
      ] : undefined}
      onOk={() => void run(sns)} okButtonProps={{ danger: command === 'restart', disabled: !sns.length || !!busy }}
      okText={t('common.confirm')} cancelText={t('common.cancel')}>
      <Space direction="vertical" size={14} style={{ width: '100%' }}>
        <Typography.Text strong>{t('dev.batchControlConfirm', { count: sns.length, cmd: action })}</Typography.Text>
        {started ? <>
          <Alert showIcon type="info" message={t(busy === 'sending' ? 'dev.batchBusy' : 'dev.retryHint')} />
          <BatchResults name="control" rows={rows} busy={!!busy} onRetry={(targets) => void run(targets)} />
        </> : <>
          <Select value={command} style={{ width: '100%' }} onChange={setCommand} options={[
            { label: t('dev.queryStatus'), value: 'query_status' },
            { label: t('dev.restartDevice'), value: 'restart' },
          ]} />
          {command === 'restart' && <Alert showIcon type="warning" message={t('dev.restartHint')} />}
          <div style={{ maxHeight: 160, overflowY: 'auto', overflowWrap: 'anywhere' }}>{sns.join(', ')}</div>
        </>}
      </Space>
    </Modal>
  )
}
