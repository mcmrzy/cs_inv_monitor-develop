import { useState } from 'react'
import { Button, Popconfirm, Space, Table, Tag, Typography } from 'antd'
import { DownloadOutlined, ReloadOutlined } from '@ant-design/icons'
import useTranslation from '@/hooks/useTranslation'

export type BatchResultRow = {
  sn: string
  action: string
  state: 'sent' | 'pending' | 'acknowledged' | 'executing' | 'submitted' | 'applied' |
    'failed' | 'timeout' | 'unknown' | 'not_sent' | 'offline' | 'unsupported'
  taskId?: string
  detail?: string
  retryable?: boolean
}

export const resultColor: Record<BatchResultRow['state'], string> = {
  sent: 'processing', pending: 'default', acknowledged: 'processing', executing: 'processing',
  submitted: 'warning', applied: 'success', failed: 'error', timeout: 'warning', unknown: 'warning',
  not_sent: 'default', offline: 'orange', unsupported: 'orange',
}

export function resultCsv(rows: string[][]) {
  return '\uFEFF' + rows.map((row) => row.map((value) => {
    // Quote cells and neutralise formulas before spreadsheet import.
    const safe = /^\s*[=+@\-]/.test(value) ? "'" + value : value
    return '"' + safe.replace(/"/g, '""') + '"'
  }).join(',')).join('\r\n')
}

interface Props {
  rows: BatchResultRow[]
  name: string
  busy?: boolean
  onRetry?: (sns: string[]) => void
}

export default function BatchResults({ rows, name, busy, onRetry }: Props) {
  const { t } = useTranslation()
  const [selected, setSelected] = useState<React.Key[]>([])
  const retry = rows.filter((r) => r.retryable && selected.includes(r.sn)).map((r) => r.sn)
  const counts = new Map<BatchResultRow['state'], number>()
  for (const row of rows) counts.set(row.state, (counts.get(row.state) ?? 0) + 1)
  const headers = ['SN', t('dev.resultAction'), t('batch.resultStatus'), t('dev.resultTask'), t('batch.resultMessage')]
  const download = () => {
    const csv = resultCsv([headers, ...rows.map((r) =>
      [r.sn, r.action, t('dev.result.' + r.state), r.taskId ?? '', r.detail ?? ''])])
    const a = document.createElement('a')
    a.download = name + '-' + new Date().toISOString().slice(0, 10) + '.csv'
    a.href = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' }))
    a.click()
    window.setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }

  return (
    <Space direction="vertical" size={12} style={{ width: '100%' }}>
      <Space wrap>
        {[...counts].map(([state, count]) =>
          <Tag key={state} color={resultColor[state]}>{t('dev.result.' + state)} · {count}</Tag>)}
        <Button icon={<DownloadOutlined />} onClick={download} disabled={!rows.length}>{t('dev.exportResult')}</Button>
        {onRetry && <Popconfirm
          title={t('dev.confirmRetry', { count: retry.length })}
          description={<div style={{ maxWidth: 340, overflowWrap: 'anywhere' }}>{retry.join(', ')}</div>}
          disabled={busy || !retry.length}
          onConfirm={() => {
            if (!busy && retry.length) onRetry([...new Set(retry)])
            setSelected([])
          }}
        >
          <Button icon={<ReloadOutlined />} disabled={busy || !retry.length}>{t('dev.retrySelection')}</Button>
        </Popconfirm>}
      </Space>
      <Table
        size="small" dataSource={rows} rowKey={(r) => onRetry ? r.sn : JSON.stringify([r.sn, r.action, r.taskId])}
        pagination={{ pageSize: 10, showSizeChanger: false, hideOnSinglePage: true }}
        scroll={{ x: 690 }}
        rowSelection={onRetry ? {
          selectedRowKeys: selected, onChange: setSelected,
          getCheckboxProps: (row) => ({ disabled: busy || !row.retryable }),
        } : undefined}
        columns={[
          { title: headers[0], dataIndex: 'sn', width: 170 },
          { title: headers[1], dataIndex: 'action', width: 130 },
          { title: headers[2], width: 148,
            filters: [...counts.keys()].map((state) => ({ text: t('dev.result.' + state), value: state })),
            onFilter: (value, row) => row.state === value,
            render: (_, row) => <Tag color={resultColor[row.state]}>{t('dev.result.' + row.state)}</Tag> },
          { title: headers[3], dataIndex: 'taskId', width: 135,
            render: (id) => id ? <Typography.Text copyable style={{ overflowWrap: 'anywhere' }}>{id}</Typography.Text> : '—' },
          { title: headers[4], dataIndex: 'detail', render: (detail) => detail || '—' },
        ]}
      />
    </Space>
  )
}
