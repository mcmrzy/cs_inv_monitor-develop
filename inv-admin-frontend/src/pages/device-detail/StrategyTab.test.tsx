import { fireEvent, screen, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { expect, it } from 'vitest'
import { server } from '@/test/mocks/server'
import { renderAsAdmin } from '@/test/test-utils'
import StrategyTab from './StrategyTab'

const sn = 'ENERGY-01'
const devices = `/api/v1/devices/by-sn/${sn}`
const plans = `${devices}/energy-schedule`
const ok = (data: unknown) => HttpResponse.json({ code: 0, data })
const schedule = {
  device_sn: sn,
  timezone: 'Asia/Shanghai',
  revision: 7,
  enabled: true,
  can_edit: true,
  periods: [{ id: 'evening', action: 'battery_discharge', start: '20:00', end: '22:00', days: [1, 2, 3, 4, 5], reserve_soc_pct: 30 }],
  settings: { reserve_soc_pct: 30 },
  capabilities: [{ action: 'battery_discharge', available: true }],
}

function mockStrategy(nextSchedule = schedule) {
  server.use(
    http.get(plans, () => ok(nextSchedule)),
    http.get(`${plans}/advice`, () => ok({ status: 'limited', missing_inputs: [], suggestions: [] })),
    http.get(`${plans}/runs`, () => ok([])),
    http.get(`${devices}/control-overrides`, () => ok([])),
  )
}

it('saves a change with If-Match and retains periods and strategy settings', async () => {
  mockStrategy()
  let requestBody: unknown
  let revision: string | null | undefined
  server.use(http.put(plans, async ({ request }) => {
    requestBody = await request.json()
    revision = request.headers.get('if-match')
    return ok({ ...schedule, revision: 8, enabled: false })
  }))
  renderAsAdmin(<StrategyTab sn={sn} />)
  fireEvent.click(await screen.findByRole('switch', { name: '启用定时计划' }))
  fireEvent.click(screen.getByRole('button', { name: '保存计划' }))
  await waitFor(() => expect(revision).toBe('7'))
  expect(requestBody).toEqual({
    timezone: schedule.timezone, enabled: false, periods: schedule.periods, settings: schedule.settings,
  })
})

it('shows a saved plan to a viewer and restricts write controls', async () => {
  mockStrategy({ ...schedule, can_edit: false })
  renderAsAdmin(<StrategyTab sn={sn} />)
  expect((await screen.findAllByText('电池给负载供电')).length).toBeGreaterThan(0)
  expect(screen.getByRole('switch', { name: '启用定时计划' })).toBeDisabled()
  expect(screen.queryByRole('button', { name: '保存计划' })).not.toBeInTheDocument()
})

it('saves the smart-charge deadline and a midnight grid window and explains forecast coverage', async () => {
  mockStrategy()
  let sent: unknown
  server.use(
    http.get(`${plans}/advice`, () => ok({
      status: 'ready', missing_inputs: [], suggestions: [], notes: ['forecast_covers_need'],
      ready_at: '2026-12-10T23:00:00Z', ready_soc_pct: 60,
    })),
    http.put(plans, async ({ request }) => {
      sent = await request.json()
      return ok({ ...schedule, ...(sent as object), revision: 8 })
    }),
  )
  renderAsAdmin(<StrategyTab sn={sn} />)
  fireEvent.click(await screen.findByRole('switch', { name: '启用按时备电建议' }))
  const automatic = screen.getByRole('switch', { name: '允许自动市电充电' })
  expect(automatic).not.toBeChecked()
  fireEvent.click(automatic)
  fireEvent.change(screen.getByRole('textbox', { name: '市电窗口结束' }), { target: { value: '24:00' } })
  fireEvent.change(screen.getByRole('spinbutton', { name: '到点最低电量 (%)' }), { target: { value: '55' } })
  fireEvent.change(screen.getByRole('spinbutton', { name: '最大市电充电功率 (kW)' }), { target: { value: '1.5' } })
  fireEvent.click(screen.getByRole('button', { name: '保存计划' }))
  await waitFor(() => expect(sent).toMatchObject({
    settings: {
      reserve_soc_pct: 30,
      smart_charge: { ready_by: '07:00', grid_start: '22:00', grid_end: '24:00', minimum_soc_pct: 55, max_charge_kw: 1.5, automatic: true },
    },
  }))
  expect(await screen.findByText('预计光伏发电与当前电量可满足需要。')).toBeInTheDocument()
  expect(screen.getByText('2026-12-11 07:00 前的备电目标为 60%')).toBeInTheDocument()
})

it('preserves the advised power cap in the one-time charging rule', async () => {
  mockStrategy({ ...schedule, capabilities: [...schedule.capabilities, { action: 'ac_charge', available: true }] })
  let sent: unknown
  server.use(
    http.get(`${plans}/advice`, () => ok({
      status: 'ready', timezone: 'Asia/Shanghai', missing_inputs: [], suggestions: [{
        action: 'ac_charge', start_at: '2099-12-10T14:00:00Z', end_at: '2099-12-10T15:00:00Z',
        target_soc_pct: 50, max_charge_kw: 1.5, reason_code: 'ready_by_target',
      }],
    })),
    http.put(plans, async ({ request }) => {
      sent = await request.json()
      return ok({ ...schedule, ...(sent as object), revision: 8 })
    }),
  )
  renderAsAdmin(<StrategyTab sn={sn} />)
  fireEvent.click(await screen.findByRole('button', { name: '添加为单次规则' }))
  expect(screen.getAllByText('充电功率上限 1.5 kW')).toHaveLength(2)
  fireEvent.click(screen.getByRole('button', { name: '保存计划' }))
  await waitFor(() => expect(sent).toMatchObject({ periods: expect.arrayContaining([{
    id: expect.any(String), action: 'ac_charge', date: '2099-12-10', start: '22:00', end: '23:00',
    target_soc_pct: 50, max_charge_kw: 1.5,
  }]) }))
})

it('shows the saved station timer, pause window and measured zero estimates', async () => {
  mockStrategy()
  server.use(
    http.get(plans, () => ok({ ...schedule, next_action: { action: 'ac_charge', at: '2099-12-10T15:30:00Z', armed: true } })),
    http.get(`${devices}/control-overrides`, () => ok([{ id: 7, domain: 'schedule', value: { paused: true }, expires_at: '2099-12-11T00:00:00Z' }])),
    http.get(`${plans}/advice`, () => ok({ status: 'limited', suggestions: [], forecast_today_kwh: 0, month_saving: 0, currency: 'CNY', month_sample_hours: 3 })),
  )
  renderAsAdmin(<StrategyTab sn={sn} />)
  expect(await screen.findByText(/下次定时动作 · 2099-12-10 23:30/)).toBeInTheDocument()
  expect(await screen.findByText(/该时段处于暂停期/)).toBeInTheDocument()
  expect(await screen.findByText('今日预计发电 0.0 kWh')).toBeInTheDocument()
  expect(screen.getByText(/本月光伏自用预计节省 0.00 CNY/)).toBeInTheDocument()
  expect(screen.queryByText(/按当前负载可用约/)).not.toBeInTheDocument()
})
