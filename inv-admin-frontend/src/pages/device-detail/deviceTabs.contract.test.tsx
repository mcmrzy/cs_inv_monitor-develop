/**
 * 设备详情 Tab 契约测试（第二轮审计修复回归）：
 *  - P0-1: DiagnosticsTab 自检/复位命令载荷使用 { command, params }（对齐 ControlRequest）
 *  - P0-2: InstallTab 电池配置 upsert 载荷包含 profile_id + capacity_ah（后端硬校验）
 *  - P1-1: BmsTab 功率 W→kW（/1000）、容量 Ah 直接展示（不再 /10）
 */
import { beforeEach, describe, it, expect, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { server } from '@/test/mocks/server'
import { renderAsAdmin } from '@/test/test-utils'
import DiagnosticsTab from './DiagnosticsTab'
import InstallTab from './InstallTab'
import BmsTab from './BmsTab'

vi.mock('@/lib/echarts', () => ({
  default: () => <div data-testid="echarts-mock">chart</div>,
}))

const API_BASE = '/api/v1'
const SN = 'INVCONTRACT01'

beforeEach(() => {
  server.use(
    http.get(`${API_BASE}/devices/by-sn/${SN}/control-capabilities`, () => HttpResponse.json({ code: 0, data: [
      { command_code: 'self_test', is_enabled: true, can_execute: true },
      { command_code: 'fault_reset', is_enabled: true, can_execute: false, disabled_reason: 'permission_denied' },
    ] })),
    http.get(`${API_BASE}/devices/by-sn/${SN}`, ({ request }) => {
      if (new URL(request.url).searchParams.get('include_service') !== 'true') return new HttpResponse(null, { status: 400 })
      return HttpResponse.json({ code: 0, data: { device: { sn: SN, model: '3KU', firmware_esp: '0.6.14' },
        diagnostics: { state: 'bms_fault', board: 'online', inverter: 'online', bms: 'offline',
          timeline: [{ created_at: '2026-11-03T03:00:01Z', event_type: 'factory_test', detail: '出厂测试 PASS' }],
          upgrades: [{ created_at: '2026-11-04T03:00:01Z', status: 'failed', version: '0.6.15' }] } } })
    }),
    http.get(`${API_BASE}/devices/by-sn/${SN}/lifecycle`, () => HttpResponse.json({ code: 0, data: { items: [], total: 0 } })),
    http.get(`${API_BASE}/devices/by-sn/${SN}/realtime`, () => HttpResponse.json({ code: 0, data: {
      online: true, data_time: new Date().toISOString(), realtime: { ac_output_voltage: 230 },
    } })),
  )
})

describe('DiagnosticsTab 命令契约（P0-1）', () => {
  it('自检投递不确定时锁定操作，只查询原设备和原任务直至确认', async () => {
    let sent = 0
    let polls = 0
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/control-state`, () => HttpResponse.json({ code: 0, data: {} })),
      http.post(`${API_BASE}/devices/by-sn/${SN}/control`, () => {
        sent++
        return HttpResponse.json({ code: 503, reject_code: 'DELIVERY_UNKNOWN', task_id: 'original' }, { status: 503 })
      }),
      http.get(`${API_BASE}/devices/by-sn/${SN}/commands`, ({ request }) => {
        const query = new URL(request.url).searchParams
        const receipt = query.get('task_id') === 'original' && query.get('page_size') === '1'
        if (receipt) polls++
        const items = receipt ? [
          { task_id: 'original', device_sn: 'other', status: 'failed' },
          { task_id: 'original', device_sn: SN, status: polls > 1 ? 'completed' : 'pending' },
        ] : []
        return HttpResponse.json({ code: 0, data: { items, total: items.length } })
      }),
    )
    renderAsAdmin(<DiagnosticsTab sn={SN} />)
    const button = await screen.findByRole('button', { name: /执行自检/ })
    await waitFor(() => expect(button).toBeEnabled())
    fireEvent.click(button)
    fireEvent.click(button)
    await waitFor(() => expect(polls).toBe(1))
    expect(button).toBeDisabled()
    expect(await screen.findByText(/正在查询原任务 original/)).toBeInTheDocument()
    await waitFor(() => expect(button).toBeEnabled(), { timeout: 4500 })
    expect(polls).toBe(2)
    expect(sent).toBe(1)
    expect(await screen.findByText(/original.*已确认生效/)).toBeInTheDocument()
  })

  it('实际发送前重新获取能力，已被禁用的自检不会发出', async () => {
    let allowed = true
    let sent = 0
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/control-capabilities`, () => HttpResponse.json({ code: 0, data: [
        { command_code: 'self_test', is_enabled: true, can_execute: allowed, disabled_reason: allowed ? undefined : 'offline' },
      ] })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/control-state`, () => HttpResponse.json({ code: 0, data: {} })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/commands`, () => HttpResponse.json({ code: 0, data: { items: [], total: 0 } })),
      http.post(`${API_BASE}/devices/by-sn/${SN}/control`, () => {
        sent++
        return HttpResponse.json({ code: 0, data: { task_id: 'unexpected' } })
      }),
    )
    renderAsAdmin(<DiagnosticsTab sn={SN} />)
    const button = await screen.findByRole('button', { name: /执行自检/ })
    await waitFor(() => expect(button).toBeEnabled())
    allowed = false
    fireEvent.click(button)
    await waitFor(() => expect(button).toBeDisabled())
    await screen.findByText(/设备离线/)
    expect(sent).toBe(0)
  })

  it('shows service milestones and disables commands when the board is offline despite synced configuration', async () => {
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/control-state`, () => HttpResponse.json({ code: 0, data: { sync_status: 'in_sync' } })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/realtime`, () => HttpResponse.json({ code: 0, data: { online: false } })),
    )
    renderAsAdmin(<DiagnosticsTab sn={SN} />)
    expect(await screen.findByText('出厂测试 PASS')).toBeInTheDocument()
    expect(screen.getByText('0.6.15')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /执行自检/ })).toBeDisabled()
  })

  it('自检命令载荷为 { command: "self_test", params: {} }', async () => {
    const bodies: Record<string, unknown>[] = []
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/control-state`, () =>
        HttpResponse.json({
          code: 0, message: 'success',
          data: { sync_status: 'in_sync', desired: {}, reported: {} },
        })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/commands`, () =>
        HttpResponse.json({ code: 0, message: 'success', data: { items: [], total: 0 } })),
      http.post(`${API_BASE}/devices/by-sn/${SN}/control`, async ({ request }) => {
        bodies.push(await request.json() as Record<string, unknown>)
        return HttpResponse.json({ code: 0, message: 'success', data: { task_id: 'task-1' } })
      }),
    )

    renderAsAdmin(<DiagnosticsTab sn={SN} />)

    const btn = await screen.findByRole('button', { name: /执行自检/ })
    await waitFor(() => expect(btn).not.toBeDisabled())
    fireEvent.click(btn)

    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]).toEqual({ command: 'self_test', params: {} })
    expect(bodies[0].command_code).toBeUndefined()
    expect(bodies[0].args).toBeUndefined()
  })
})

describe('InstallTab 电池配置契约（P0-2）', () => {
  it('绑定电池配置载荷包含 profile_id 与 capacity_ah', async () => {
    const bodies: Record<string, unknown>[] = []
    server.use(
      http.get(`${API_BASE}/battery-profiles`, () =>
        HttpResponse.json({
          code: 0, message: 'success',
          data: [{
            id: 7, name: 'P48100', brand: 'TestBrand', nominal_voltage: 48,
            nominal_capacity: 100, chemistry: 'LiFePO4',
          }],
        })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/battery-config`, () =>
        HttpResponse.json({ code: 0, message: 'success', data: {} })),
      http.put(`${API_BASE}/devices/by-sn/${SN}/battery-config`, async ({ request }) => {
        bodies.push(await request.json() as Record<string, unknown>)
        return HttpResponse.json({ code: 0, message: 'success', data: null })
      }),
    )

    renderAsAdmin(<InstallTab sn={SN} />)

    // 选择电池模板（选择后 capacity_ah 自动预填模板标称容量 100）
    await waitFor(() => {
      expect(document.querySelector('.ant-select')?.classList.contains('ant-select-disabled')).toBe(false)
    })
    fireEvent.mouseDown(document.querySelector('.ant-select-selector')!)
    fireEvent.click(await screen.findByText(/P48100/))

    fireEvent.click(await screen.findByRole('button', { name: /绑定电池配置/ }))

    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0].profile_id).toBe(7)
    expect(bodies[0].capacity_ah).toBe(100)
    expect((bodies[0] as Record<string, unknown>).installer_limits).toEqual(expect.any(Object))
  })
})

const BMS_FLAT_FIELDS = {
  bms_online: 1, bms_soc: 80, bms_soh: 98,
  bms_capacity_remain: 100, bms_capacity_full: 102.4, bms_capacity_design: 100,
  bms_cycle_count: 12,
  bms_cell_voltage_max: 3350, bms_cell_voltage_min: 3340, bms_cell_voltage_diff: 10,
  bms_cell_temp_max: 30, bms_cell_temp_min: 28,
  bms_mos_temp: 31, bms_env_temp: 25, bms_pcb_temp: 29,
  bms_battery_work_mode: 1, bms_mos_status: 3,
  bms_chg_request_current: 50, bms_chg_request_voltage: 58.4,
  bms_fault_status: 0, bms_alarm_w0: 0, bms_alarm_w1: 0, bms_alarm_w2: 0,
  bms_total_chg_capacity: 1234, bms_total_dsg_capacity: 1200,
  bms_balance_bitmap: 0,
}

/** 构造 realtime 响应：bms 组按 shape 决定展平（business-api 解包后）或带 data 包裹（设备端原始） */
function bmsRealtimeResponse(bmsShape: 'flat' | 'wrapped') {
  return HttpResponse.json({
    code: 0, message: 'success',
    data: {
      online: true,
      data_time: new Date().toISOString(),
      realtime: {
        bat: {
          battery_charge_power: 2200, battery_discharge_power: 0,
          battery_soc: 80, battery_voltage: 51.2, battery_current: 43,
        },
        bms: bmsShape === 'flat' ? BMS_FLAT_FIELDS : { data: BMS_FLAT_FIELDS },
      },
    },
  })
}

describe('BmsTab 数据形态与单位换算（P1-1）', () => {
  it('展平形态（线上真实响应）能渲染，功率 2200W → 2.20 kW、容量 100Ah 不再缩小', async () => {
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/realtime`, () => bmsRealtimeResponse('flat')),
      http.get(`${API_BASE}/devices/by-sn/${SN}/telemetry`, () =>
        HttpResponse.json({ code: 0, message: 'success', data: { items: [], total: 0 } })),
    )

    renderAsAdmin(<BmsTab sn={SN} />)

    // 回归：business-api GetRealtimeData 解包 bms.data 后，旧实现读 rt.bms.data 永远命中空态
    expect(await screen.findByText('2.20 kW')).toBeInTheDocument()
    expect(await screen.findByText('100.0 Ah')).toBeInTheDocument()
    expect(screen.getByText('102.4 Ah (FCC)')).toBeInTheDocument()
    expect(screen.queryByText(/未接入储能电池/)).not.toBeInTheDocument()
  })

  it('设备端原始 data 包裹形态同样兼容', async () => {
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/realtime`, () => bmsRealtimeResponse('wrapped')),
      http.get(`${API_BASE}/devices/by-sn/${SN}/telemetry`, () =>
        HttpResponse.json({ code: 0, message: 'success', data: { items: [], total: 0 } })),
    )

    renderAsAdmin(<BmsTab sn={SN} />)

    expect(await screen.findByText('2.20 kW')).toBeInTheDocument()
    expect(await screen.findByText('100.0 Ah')).toBeInTheDocument()
  })
})

describe('DiagnosticsTab 命令记录字段映射（P1-2）', () => {
  it('按 business-api 字段名渲染命令/时间/响应三列', async () => {
    server.use(
      http.get(`${API_BASE}/devices/by-sn/${SN}/control-state`, () =>
        HttpResponse.json({
          code: 0, message: 'success',
          data: { sync_status: 'unknown', desired: {}, reported: {} },
        })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/commands`, () =>
        HttpResponse.json({
          code: 0, message: 'success',
          data: {
            items: [{
              id: 1, device_sn: SN, command_name: 'self_test', command_label: 'self_test',
              task_id: 'task-1', status: 'success', created_at: '2026-09-09T02:00:00Z',
              result_message: '自检完成',
            }],
            total: 1, page: 1, page_size: 20,
          },
        })),
    )

    renderAsAdmin(<DiagnosticsTab sn={SN} />)

    // 命令名不再空白（旧实现读 command_code 恒为 undefined）
    expect(await screen.findByText('self_test')).toBeInTheDocument()
    // A legacy success has no explicit submission or application stage.
    expect(await screen.findByText('结果未知')).toBeInTheDocument()
    expect(screen.queryByText('已确认生效')).not.toBeInTheDocument()
    // 响应列取 result_message
    expect(await screen.findByText('自检完成')).toBeInTheDocument()
    // 时间列不再恒为 '-'
    expect(await screen.findByText(/2026-09-09/)).toBeInTheDocument()
  })
})

describe('InstallTab 未绑定模板（404）不报错（P1-3）', () => {
  it('battery-config 404 时渲染空表单且不显示错误提示', async () => {
    server.use(
      http.get(`${API_BASE}/battery-profiles`, () =>
        HttpResponse.json({ code: 0, message: 'success', data: [] })),
      http.get(`${API_BASE}/devices/by-sn/${SN}/battery-config`, () =>
        HttpResponse.json({ code: 404, message: '设备未配置电池模板' }, { status: 404 })),
    )

    renderAsAdmin(<InstallTab sn={SN} />)

    expect(await screen.findByRole('button', { name: /绑定电池配置/ })).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.queryByText(/操作失败|设备未配置电池模板/)).not.toBeInTheDocument()
    })
  })
})
