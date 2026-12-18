import { afterEach, describe, it, expect, vi } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { renderAsAdmin } from '@/test/test-utils'
import { deviceApi } from '@/services/deviceApi'
import DevicesPage from './index'
import { buildBatchOtaDeepLink } from './index'

describe('DevicesPage', () => {
  afterEach(() => vi.restoreAllMocks())

  it('行内重启先确认设备，按原任务查询，未确认时不显示生效', async () => {
    const sn = 'INV-RESTART'
    vi.spyOn(deviceApi, 'getDevices').mockResolvedValue({
      data: { code: 0, data: { items: [{ sn, status: 1 }], total: 1 } },
    } as any)
    vi.spyOn(deviceApi, 'getControlCapabilities').mockResolvedValue({
      data: { code: 0, data: [{ command_code: 'restart', is_enabled: true, can_execute: true }] },
    } as any)
    const send = vi.spyOn(deviceApi, 'sendCommand').mockRejectedValue({
      response: { status: 503, data: { reject_code: 'DELIVERY_UNKNOWN', task_id: 'restart-123' } },
    })
    const read = vi.spyOn(deviceApi, 'getCommands').mockResolvedValue({
      data: { code: 0, data: { items: [{ device_sn: sn, task_id: 'restart-123', status: 'success' }], total: 1 } },
    } as any)
    renderAsAdmin(<DevicesPage />)
    const row = (await screen.findByText(sn)).closest('tr')!
    fireEvent.mouseEnter(within(row).getByRole('button', { name: /更\s*多/ }))
    fireEvent.click(await screen.findByText('重启设备'))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(sn)).toBeInTheDocument()
    expect(send).not.toHaveBeenCalled()
    fireEvent.click(within(dialog).getByRole('button', { name: '确认重启' }))
    expect(await screen.findByText(/restart-123.*结果未知/)).toBeInTheDocument()
    expect(send).toHaveBeenCalledExactlyOnceWith(sn, { command: 'restart', params: {} })
    expect(read).toHaveBeenCalledWith(sn, { task_id: 'restart-123', page_size: 1 })
  })

  it('shows the current owner and distinguishes unbound devices from owners without a nickname', async () => {
    vi.spyOn(deviceApi, 'getDevices').mockResolvedValue({
      data: { code: 0, data: { items: [
        { sn: 'OWNER-NAMED', user_id: 41, owner: { nickname: '屋顶电站用户', phone: '13800000041' } },
        { sn: 'OWNER-PHONE', user_id: 42, owner: { nickname: '', phone: '13800000042' } },
        { sn: 'OWNER-ID', user_id: 43, owner: null },
        { sn: 'OWNER-UNBOUND', user_id: 0, owner: null },
      ], total: 4 } },
    } as any)
    renderAsAdmin(<DevicesPage />)

    await screen.findByText('OWNER-NAMED')
    expect(screen.getByRole('columnheader', { name: '当前归属人' })).toBeInTheDocument()
    for (const [sn, label] of [
      ['OWNER-NAMED', '屋顶电站用户'],
      ['OWNER-PHONE', '13800000042'],
      ['OWNER-ID', '用户 #43'],
      ['OWNER-UNBOUND', '未绑定'],
    ]) {
      const row = screen.getByText(sn).closest('tr')!
      expect(within(row).getByText(label)).toBeInTheDocument()
    }
  })

  it('builds batch OTA deep links that preserve the tasks tab', () => {
    expect(buildBatchOtaDeepLink(['INV20250001', 'INV/2'])).toBe(
      '/ota?tab=tasks&create=1&sns=INV20250001%2CINV%2F2',
    )
  })
  it('renders device table rows from the device list API', async () => {
    renderAsAdmin(<DevicesPage />)

    // MSW /devices 返回 mockDevices（INV20250001/2/3）
    expect(await screen.findByText('INV20250001')).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getByText('INV20250002')).toBeInTheDocument()
    })
  })

  it('renders toolbar actions', async () => {
    renderAsAdmin(<DevicesPage />)

    expect(await screen.findByText('添加设备')).toBeInTheDocument()
    expect(screen.getByText('绑定设备')).toBeInTheDocument()
  })

  it('passes diagnostic filters to the server and resets the page', async () => {
    const list = vi.spyOn(deviceApi, 'getDevices')
    renderAsAdmin(<DevicesPage />)
    const filter = await screen.findByRole('button', { name: '最新升级失败' })
    fireEvent.click(filter)
    await waitFor(() => expect(list).toHaveBeenCalledWith(expect.objectContaining({ issue: 'ota_failed', page: 1 })))
    fireEvent.click(filter)
    await waitFor(() => expect(list.mock.lastCall?.[0].issue).toBeUndefined())
  })

  it('renders search form controls', async () => {
    renderAsAdmin(<DevicesPage />)

    await waitFor(() => {
      expect(document.querySelectorAll('.ant-select').length).toBeGreaterThan(0)
    })
  })

  it('renders device status tags', async () => {
    renderAsAdmin(<DevicesPage />)

    await waitFor(() => {
      expect(document.querySelectorAll('.ant-tag').length).toBeGreaterThan(0)
    })
  })
})
