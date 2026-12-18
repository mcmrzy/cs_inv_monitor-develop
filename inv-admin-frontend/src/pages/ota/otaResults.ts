import type { BatchResultRow } from '@/components/BatchResults'
import type { DeviceUpgrade } from '@/types'

const states: Partial<Record<string, BatchResultRow['state']>> = {
  success: 'applied', succeeded: 'applied', failed: 'failed', timeout: 'timeout',
  pending: 'pending', downloading: 'executing', upgrading: 'executing',
  cancelled: 'not_sent', blocked: 'unsupported', skipped: 'not_sent',
}

export function otaResults(devices: DeviceUpgrade[], taskId: number | string | null) {
  const first = devices[0]?.firmware_id
  const unique = new Set(devices.map((d) => d.device_sn)).size === devices.length
  // A multi-chip or package task cannot be represented by the single-firmware wizard.
  const firmwareID = unique && first > 0 && devices.every((d) =>
    d.device_sn && d.firmware_id === first && !d.upgrade_package_id) ? first : null
  const rows = devices.map((d): BatchResultRow => ({
    sn: d.device_sn,
    action: [d.target_chip, d.firmware_version].filter(Boolean).join(' '),
    state: Object.prototype.hasOwnProperty.call(states, d.status) ? states[d.status] ?? 'unknown' : 'unknown',
    taskId: String(d.task_id ?? taskId ?? ''),
    detail: d.error_message || d.stage || d.status,
    retryable: firmwareID !== null && d.status === 'failed',
  }))
  return { rows, firmwareID }
}
