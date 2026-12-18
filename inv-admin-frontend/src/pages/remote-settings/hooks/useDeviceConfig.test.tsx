import { act, cleanup, render, waitFor } from '@testing-library/react'
import { QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createTestQueryClient } from '@/test/test-utils'
import { useDeviceConfig } from './useDeviceConfig'
import useAuthStore from '@/stores/authStore'

const mocks = vi.hoisted(() => ({
  success: vi.fn(), info: vi.fn(), error: vi.fn(), warning: vi.fn(), confirm: vi.fn(),
  sendCommand: vi.fn(), getControlState: vi.fn(),
  getConfigSchema: vi.fn(), getControlCapabilities: vi.fn(), getCommands: vi.fn(), getRealtime: vi.fn(),
}))
vi.mock('antd', () => ({ App: { useApp: () => ({ message: mocks, modal: { confirm: mocks.confirm } }) } }))
vi.mock('@/hooks/useTranslation', () => ({ default: () => ({ t: (key: string) => key }) }))
vi.mock('@/services/deviceApi', () => ({ deviceApi: {
  getConfigSchema: mocks.getConfigSchema,
  getControlCapabilities: mocks.getControlCapabilities,
  getCommands: mocks.getCommands,
  getRealtime: mocks.getRealtime,
  getControlState: mocks.getControlState, sendCommand: mocks.sendCommand,
} }))

let cfg: ReturnType<typeof useDeviceConfig>
let state: Record<string, unknown>
function Harness({ sn = 'test-sn', online = false }: { sn?: string; online?: boolean }) {
  cfg = useDeviceConfig(sn, online)
  return null
}
async function setup(online?: boolean) {
  const client = createTestQueryClient()
  const view = render(<QueryClientProvider client={client}><Harness online={online} /></QueryClientProvider>)
  await waitFor(() => expect(cfg.stateLoading).toBe(false))
  return view
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.confirm.mockReset()
  mocks.getConfigSchema.mockResolvedValue({ data: { data: [] } })
  mocks.getControlCapabilities.mockResolvedValue({ data: { data: [
    { command_code: 'query_config', is_enabled: true },
  ] } })
  mocks.getCommands.mockResolvedValue({ data: { data: { items: [] } } })
  mocks.getRealtime.mockResolvedValue({ data: { data: { online: true, data_time: new Date().toISOString(), realtime: { ac_output_voltage: 0 } } } })
  useAuthStore.setState({ permissions: ['devices:control'] })
  state = {
    reported: { set_output_priority: 1 }, desired: { set_output_priority: 0, set_buzzer: 1 },
    reported_at: '2026-10-20T01:00:00Z', reported_revision: 10,
  }
  mocks.getControlState.mockImplementation(async () => ({ data: { data: state } }))
  mocks.sendCommand.mockResolvedValue({ data: { data: { task_id: 'read-1' } } })
})
afterEach(() => { cleanup(); vi.useRealTimers() })

describe('设备实际参数与读取闭环', () => {
  it('发送结果未知时只跟踪原任务，忽略其他任务并等待设备确认', async () => {
    mocks.getControlCapabilities.mockResolvedValue({ data: { data: [{ command_code: 'ac_on', is_enabled: true }] } })
    await setup(true)
    await waitFor(() => expect(cfg.canSendPower('ac_on')).toBe(true))
    vi.useFakeTimers()
    mocks.sendCommand.mockRejectedValueOnce({ response: { status: 503, data: {
      reject_code: 'DELIVERY_UNKNOWN', task_id: 'original',
    } } })
    mocks.getCommands.mockResolvedValue({ data: { data: { items: [
      { task_id: 'another', status: 'success', data: { stage: 'applied' } },
      { task_id: 'original', status: 'pending' },
    ] } } })
    act(() => cfg.sendPower('ac_on'))
    await act(async () => { mocks.confirm.mock.calls[0][0].onOk() })
    expect(cfg.sendingKey).toBe('ac_on')
    expect(mocks.warning).toHaveBeenCalledWith('remote.deliveryTracking')
    expect(mocks.getCommands).toHaveBeenCalledWith('test-sn', { task_id: 'original', page_size: 1 })
    expect(mocks.error).not.toHaveBeenCalled()
    expect(mocks.success).not.toHaveBeenCalled()
    act(() => cfg.sendPower('ac_on'))
    mocks.getCommands.mockResolvedValue({ data: { data: { items: [
      { task_id: 'original', status: 'success', data: { stage: 'completed' } },
    ] } } })
    await act(async () => { await vi.advanceTimersByTimeAsync(1_100) })
    expect(mocks.success).toHaveBeenCalledWith('remote.readbackVerified')
    expect(cfg.sendingKey).toBeNull()
    expect(mocks.sendCommand).toHaveBeenCalledTimes(1)
  })

  it('读取投递不确定时保留读取前的基准，只接受更新的回报', async () => {
    await setup(true)
    vi.useFakeTimers()
    mocks.sendCommand.mockRejectedValueOnce({ response: { data: { reject_code: 'DELIVERY_UNKNOWN', task_id: 'read-id' } } })
    await act(async () => { await cfg.readCurrent() })
    expect(cfg.reading).toBe(true)
    expect(mocks.getCommands).toHaveBeenCalledWith('test-sn', { task_id: 'read-id', page_size: 1 })
    expect(mocks.success).not.toHaveBeenCalled()
    state = { ...state, reported_at: '2026-10-20T01:00:01Z' }
    await act(async () => { await vi.advanceTimersByTimeAsync(1_100) })
    expect(mocks.success).toHaveBeenCalledWith('remote.readSuccess')
    expect(mocks.sendCommand).toHaveBeenCalledTimes(1)
  })

  it('设备回报值覆盖历史下发值，未回报字段保持未知', async () => {
    await setup(true)
    expect(cfg.getEditValue('set_output_priority')).toBe(1)
    expect(cfg.getSummaryValue('set_output_priority')).toBe(1)
    expect(cfg.getEditValue('set_buzzer')).toBeUndefined()
    expect(cfg.getSummaryValue('set_buzzer')).toBeUndefined()
    expect(cfg.isSynced('set_output_priority')).toBe('pending')
  })

  it('指令发出后继续等待，新回报即使版本不变也完成读取', async () => {
    await setup(true)
    vi.useFakeTimers()
    await act(async () => { await cfg.readCurrent() })
    expect(cfg.reading).toBe(true)
    expect(mocks.success).not.toHaveBeenCalled()
    await act(async () => { await vi.advanceTimersByTimeAsync(1_001) })
    expect(cfg.reading).toBe(true)
    state = { ...state, reported_at: '2026-10-20T01:00:01Z', reported: { set_output_priority: 2 } }
    await act(async () => { await vi.advanceTimersByTimeAsync(1_001) })
    expect(cfg.reading).toBe(false)
    expect(cfg.getEditValue('set_output_priority')).toBe(2)
    expect(mocks.success).toHaveBeenCalledWith('remote.readSuccess')
  })

  it('旧回报或仅下发意图更新不能完成读取，30秒后提示超时', async () => {
    await setup(true)
    vi.useFakeTimers()
    await act(async () => { await cfg.readCurrent() })
    state = { ...state, updated_at: '2026-10-20T01:01:00Z', desired: { set_output_priority: 2 } }
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(cfg.reading).toBe(false)
    expect(mocks.success).not.toHaveBeenCalled()
    expect(mocks.warning).toHaveBeenCalledWith('remote.readTimeout')
  })

  it('命令下发失败时结束读取并显示错误', async () => {
    await setup(true)
    mocks.sendCommand.mockRejectedValueOnce({ response: { data: { reject_code: 'DEVICE_OFFLINE', task_id: 'do-not-track', reject_detail: 'offline', message: 'rejected' } } })
    await act(async () => { await cfg.readCurrent() })
    expect(cfg.reading).toBe(false)
    expect(mocks.error).toHaveBeenCalledWith('remote.commandSendFailed: offline')
    expect(mocks.getCommands).not.toHaveBeenCalledWith('test-sn', { task_id: 'do-not-track', page_size: 1 })
    expect(mocks.success).not.toHaveBeenCalled()
  })

  it('投递未知但无有效任务号时不将其他命令当成回执', async () => {
    await setup(true)
    mocks.sendCommand.mockRejectedValueOnce({ response: { data: { reject_code: 'DELIVERY_UNKNOWN', task_id: ' ' } } })
    await act(async () => { await cfg.readCurrent() })
    expect(cfg.reading).toBe(false)
    expect(mocks.warning).toHaveBeenCalledWith('remote.taskIdMissing')
    expect(mocks.success).not.toHaveBeenCalled()
    expect(mocks.sendCommand).toHaveBeenCalledTimes(1)
  })

  it('空配置回报不会把本次读取标记为成功', async () => {
    await setup(true)
    vi.useFakeTimers()
    await act(async () => { await cfg.readCurrent() })
    state = { ...state, reported_at: '2026-10-20T01:00:01Z', reported: {} }
    await act(async () => { await vi.advanceTimersByTimeAsync(1_001) })
    expect(cfg.reading).toBe(true)
    expect(mocks.success).not.toHaveBeenCalled()
  })

  it('重复点击只下发一次读取命令', async () => {
    await setup(true)
    await act(async () => { await Promise.all([cfg.readCurrent(), cfg.readCurrent()]) })
    expect(mocks.sendCommand).toHaveBeenCalledTimes(1)
    expect(mocks.sendCommand).toHaveBeenCalledWith('test-sn', { command: 'query_config', params: {} })
  })

  it('离开设备工作区后忽略尚未完成的查询响应', async () => {
    const view = await setup(true)
    let finish!: () => void
    mocks.sendCommand.mockImplementationOnce(() => new Promise<void>((resolve) => { finish = resolve }))
    let read!: Promise<void>
    await act(async () => { read = cfg.readCurrent(); await Promise.resolve() })
    await waitFor(() => expect(mocks.sendCommand).toHaveBeenCalledTimes(1))
    view.unmount()
    await act(async () => { finish(); await read })
    expect(mocks.success).not.toHaveBeenCalled()
    expect(mocks.warning).not.toHaveBeenCalled()
  })
  it('离线设备的远程读写保持禁用', async () => {
    mocks.getConfigSchema.mockResolvedValue({ data: { data: [{
      param_key: 'set_overload_restart', control_type: 'boolean', permission_code: 'devices:control',
    }] } })
    mocks.getControlCapabilities.mockResolvedValue({ data: { data: [
      { command_code: 'set_overload_restart', is_enabled: true },
      { command_code: 'query_config', is_enabled: true },
    ] } })
    await setup(false)
    expect(cfg.canRead).toBe(false)
    expect(cfg.canEdit('set_overload_restart')).toBe(false)
    await act(async () => { await cfg.readCurrent() })
    expect(mocks.sendCommand).not.toHaveBeenCalled()
  })

  it('远程设置等待设备 applied 回执，提交状态保持未确认', async () => {
    mocks.getConfigSchema.mockResolvedValue({ data: { data: [{
      param_key: 'set_overload_restart', control_type: 'boolean', permission_code: 'devices:control',
    }] } })
    mocks.getControlCapabilities.mockResolvedValue({ data: { data: [
      { command_code: 'set_overload_restart', is_enabled: true },
    ] } })
    await setup(true)
    await waitFor(() => expect(cfg.canEdit('set_overload_restart')).toBe(true))
    vi.useFakeTimers()
    mocks.confirm.mockImplementation((options: { onOk: () => void }) => options.onOk())
    await act(async () => { cfg.sendValue(cfg.getMeta('set_overload_restart'), 1) })
    expect(mocks.sendCommand).toHaveBeenCalledTimes(1)
    expect(mocks.sendCommand).toHaveBeenCalledWith('test-sn', { command: 'set_overload_restart', params: { value: true } })
    expect(cfg.sendingKey).toBe('set_overload_restart')
    expect(mocks.success).not.toHaveBeenCalled()
    mocks.getCommands.mockResolvedValue({ data: { data: { items: [
      { task_id: 'read-1', status: 'submitted', data: { stage: 'submitted' } },
    ] } } })
    await act(async () => { await vi.advanceTimersByTimeAsync(1_100) })
    expect(cfg.sendingKey).toBeNull()
    expect(mocks.warning).toHaveBeenCalledWith('remote.readbackUnconfirmed')
    expect(mocks.success).not.toHaveBeenCalled()
  })

  it('requires both the control permission and the configured command permission', async () => {
    const command = 'set_modbus_power_saving'
    mocks.getConfigSchema.mockResolvedValue({ data: { data: [{ param_key: command, control_type: 'boolean' }] } })
    mocks.getControlCapabilities.mockResolvedValue({ data: { data: [
      { command_code: command, is_enabled: true, permission_code: 'device:system' },
      { command_code: 'query_config', is_enabled: true },
    ] } })
    await setup(true)
    expect(cfg.canRead).toBe(true)
    expect(cfg.canEdit(command)).toBe(false)
    await act(async () => { useAuthStore.setState({ permissions: ['device:system'] }) })
    expect(cfg.canRead).toBe(false)
    expect(cfg.canEdit(command)).toBe(false)
    await act(async () => { useAuthStore.setState({ permissions: ['devices:control', 'device:system'] }) })
    expect(cfg.canEdit(command)).toBe(true)
  })


  it('waits for confirmed AC power completion and sends no scalar setting', async () => {
    mocks.getControlCapabilities.mockResolvedValue({ data: { data: [
      { command_code: 'ac_on', is_enabled: true, permission_code: 'devices:control' },
      { command_code: 'ac_off', is_enabled: false },
    ] } })
    await setup(true)
    await waitFor(() => expect(cfg.canSendPower('ac_on')).toBe(true))
    expect(cfg.canSendPower('ac_off')).toBe(false)

    act(() => cfg.sendPower('ac_on'))
    expect(mocks.sendCommand).not.toHaveBeenCalled()
    mocks.getCommands.mockResolvedValue({ data: { data: { items: [
      { task_id: 'read-1', status: 'success', data: { stage: 'completed' } },
    ] } } })
    await act(async () => { mocks.confirm.mock.calls[0][0].onOk() })
    expect(mocks.sendCommand).toHaveBeenCalledWith('test-sn', { command: 'ac_on', params: {} })
    await waitFor(() => expect(mocks.success).toHaveBeenCalledWith('remote.readbackVerified'))
  })

})

it('rechecks AC telemetry when a confirmation dialog is left open', async () => {
  mocks.getControlCapabilities.mockResolvedValue({ data: { data: [{ command_code: 'ac_on', is_enabled: true }] } })
  await setup(true)
  await waitFor(() => expect(cfg.canSendPower('ac_on')).toBe(true))
  act(() => cfg.sendPower('ac_on'))
  vi.useFakeTimers()
  vi.setSystemTime(Date.now() + 301_000)
  await act(async () => { mocks.confirm.mock.calls[0][0].onOk() })
  expect(mocks.sendCommand).not.toHaveBeenCalled()
})

it('blocks power when only the communication board is online', async () => {
  mocks.getControlCapabilities.mockResolvedValue({ data: { data: [{ command_code: 'ac_on', is_enabled: true }] } })
  mocks.getRealtime.mockResolvedValue({ data: { data: { online: true, data_time: new Date().toISOString(),
    diagnostics: { state: 'inverter_fault' }, realtime: { ac_output_voltage: 0 } } } })
  await setup(true)
  await waitFor(() => expect(mocks.getRealtime).toHaveBeenCalled())
  expect(cfg.powerCommand).toBeUndefined()
  expect(cfg.canSendPower('ac_on')).toBe(false)
})

it('rechecks permissions when confirming a previously opened parameter dialog', async () => {
  const command = 'set_buzzer'
  mocks.getConfigSchema.mockResolvedValue({ data: { data: [{ param_key: command, control_type: 'boolean' }] } })
  mocks.getControlCapabilities.mockResolvedValue({ data: { data: [{ command_code: command, is_enabled: true }] } })
  await setup(true)
  await waitFor(() => expect(cfg.canEdit(command)).toBe(true))
  act(() => cfg.sendValue(cfg.getMeta(command), 1))
  act(() => useAuthStore.setState({ permissions: [] }))
  await waitFor(() => expect(cfg.canEdit(command)).toBe(false))
  await act(async () => { mocks.confirm.mock.calls[0][0].onOk() })
  expect(mocks.sendCommand).not.toHaveBeenCalled()
})
