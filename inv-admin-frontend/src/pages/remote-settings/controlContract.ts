import { commandStage, type CommandRecord } from './types'

export interface ControlCapability {
  command_code: string
  is_enabled: boolean
  can_execute?: boolean
  disabled_reason?: string
  permission_code?: string
}

export function getAcOutputState(realtime: Record<string, unknown> | null, modbus = false): boolean | undefined {
  if (!realtime) return
  const explicit = realtime.ac_output_on ?? realtime.ac_on
  if (typeof explicit === 'boolean') return explicit
  const ac = realtime.ac as Record<string, unknown> | undefined
  const voltage = [ac?.ac_output_voltage, realtime.ac_output_voltage, realtime.ac_voltage, ac?.voltage, realtime.output_voltage]
    .find((value): value is number => typeof value === 'number' && Number.isFinite(value) && value >= 0)
  if (modbus) {
    if (voltage === undefined) return
    if (voltage <= 5) return false
    return voltage >= 200 && voltage <= 260 ? true : undefined
  }
  if (voltage !== undefined) return voltage > 0
  const power = ac?.output_power ?? realtime.output_power
  if (typeof power === 'number' && Number.isFinite(power) && power > 0) return true
}

export function canUseCapability(
  capability: ControlCapability | undefined,
  hasPermission: (code: string) => boolean,
  schemaPermission?: string,
) {
  return capability?.is_enabled === true && capability.can_execute !== false && hasPermission('devices:control') &&
    (!capability.permission_code || hasPermission(capability.permission_code)) &&
    (!schemaPermission || hasPermission(schemaPermission))
}

interface DeviceDetail {
  sn?: string
  model?: string
  bound_model?: string
  reported_model?: string
  info_reported_at?: string
  firmware_esp?: string
  device_type?: string
  status?: number | string
}

export function getDeviceControlContext(data: (DeviceDetail & {
  device?: DeviceDetail
  online_status?: { online?: boolean }
  diagnostics?: { model_match?: boolean }
}) | null | undefined, sn: string) {
  const device = data?.device ?? data
  if (device?.sn !== sn) return null
  const reported = device.reported_model?.trim().toUpperCase()
  const assigned = (device.bound_model || device.model)?.trim().toUpperCase()
  const modbus = [reported, assigned].some((code) => ['PWR2KH12H1', '2KU', '3KU', '6KU', '12KU', 'CS-MB-PANEL'].includes(code ?? '')) ||
    /-modbus-(full|unified)$/i.test(device.firmware_esp?.trim() ?? '')
  const canonical = (name: string) => name === 'PWR2KH12H1' ? '2KU' : name
  const modelMismatch = data?.diagnostics?.model_match === false || Boolean(reported && assigned &&
    ['2KU', '3KU', '6KU', '12KU'].includes(canonical(reported)) && canonical(reported) !== canonical(assigned))
  const online = data?.online_status?.online ?? (device.status === 1 || device.status === 2 || device.status === 'online')
  return { online, modelMismatch, modbus, reported, label: device.bound_model || device.model || device.device_type }
}

export function getTaskId(data: { task_id?: unknown } | undefined): string | undefined {
  const id = data?.task_id
  if (typeof id === 'number' && Number.isFinite(id)) return String(id)
  if (typeof id === 'string' && id.trim()) return id.trim()
}

export function uncertainDelivery(error: unknown) {
  const body = (error as { response?: { data?: { reject_code?: string; task_id?: unknown } } })?.response?.data
  if (body?.reject_code === 'DELIVERY_UNKNOWN') return { taskId: getTaskId(body) }
}

export function findReceipt(records: CommandRecord[] | undefined, sn: string, taskId: string | undefined) {
  if (!taskId || !Array.isArray(records)) return
  return records.find((item) => getTaskId(item) === taskId && (item.device_sn == null || item.device_sn === sn))
}

export function commandErrorDetail(error: unknown): string {
  const err = error as { response?: { data?: { reject_detail?: string; message?: string } }; message?: string } | undefined
  return err?.response?.data?.reject_detail || err?.response?.data?.message || err?.message || ''
}

export function commandReadback(record: CommandRecord | undefined) {
  if (!record) return 'pending'
  const state = commandStage(record)
  return state === 'failed' || state === 'timeout' || state === 'applied' || state === 'submitted' || state === 'unknown' ? state : 'pending'
}
