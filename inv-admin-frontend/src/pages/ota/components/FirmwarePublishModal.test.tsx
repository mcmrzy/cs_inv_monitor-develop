import { describe, it, expect, vi } from 'vitest'
import { screen, fireEvent } from '@testing-library/react'
import { renderAsAdmin } from '@/test/test-utils'
import type { Firmware } from '@/types'
import FirmwarePublishModal from './FirmwarePublishModal'

const source = {
  id: '1', model: 'L10', target_chip: 'esp', version: '2.0', created_at: '2026-10-01T00:00:00Z',
  hardware_versions: [], board_codes: ['HW-1', 'HW-2'], release_status: 'draft',
} as unknown as Firmware

describe('firmware publication', () => {
  it('names all four CVTE models before a shared release', async () => {
    const onOk = vi.fn()
    const draft = { ...source, model: 'KU-MODBUS-UNIFIED', version: '0.6.72-modbus-unified', board_codes: [] }
    renderAsAdmin(<FirmwarePublishModal open firmware={draft} onOk={onOk} onCancel={vi.fn()} />)
    expect(await screen.findByText('视源机型通用固件')).toBeInTheDocument()
    expect(screen.getByPlaceholderText(/SN001/)).toBeInTheDocument()
    fireEvent.mouseDown(screen.getAllByRole('combobox')[0])
    fireEvent.click(await screen.findByText('2KU、3KU、6KU、12KU 全部设备', { selector: '.ant-select-item-option-content' }))
    fireEvent.click(screen.getByRole('button', { name: /发.*布/ }))
    expect(onOk).toHaveBeenCalledWith(expect.objectContaining({ rollout_type: 'all', rollout_percent: 100 }))
  })
  it('explains automatic signing at release time and excludes unsigned rollback candidates', async () => {
    const draft = { ...source, version: '0.6.23-modbus-unified', signature_state: 'pending' as const }
    const peers: Firmware[] = [
      { ...draft, id: '2', version: '0.6.15-modbus-unified', release_status: 'published', signature_state: 'missing' },
      { ...draft, id: '3', version: '0.6.22-modbus-unified', release_status: 'published', signature_state: 'verified' },
    ]
    renderAsAdmin(<FirmwarePublishModal open firmware={draft} publishedPeers={peers} onOk={vi.fn()} onCancel={vi.fn()} />)
    expect(await screen.findByText(/自动签名/)).toBeInTheDocument()
    fireEvent.mouseDown(screen.getAllByRole('combobox')[1])
    expect(await screen.findByText(/0\.6\.22-modbus/)).toBeInTheDocument()
    expect(screen.queryByText(/0\.6\.15-modbus/)).not.toBeInTheDocument()
  })
  it('offers every published rollback in the same model/module regardless of board range', async () => {
    const peers = [
      { ...source, id: '2', version: 'full-range', release_status: 'published' },
      { ...source, id: '3', version: 'partial-range', board_codes: ['HW-1'], release_status: 'published' },
      { ...source, id: '4', version: 'wrong-model', model: 'L20', release_status: 'published' },
      { ...source, id: '5', version: 'disabled-file', release_status: 'disabled' },
      { ...source, id: '6', version: 'no-range', board_codes: [], hardware_versions: [], release_status: 'published' },
      { ...source, id: '7', version: 'wrong-module', target_chip: 'dsp', release_status: 'published' },
    ]
    renderAsAdmin(<FirmwarePublishModal open firmware={source} publishedPeers={peers} onOk={vi.fn()} onCancel={vi.fn()} />)
    fireEvent.mouseDown(screen.getAllByRole('combobox')[1])
    expect(await screen.findByText(/full-range/, { selector: '.ant-select-item-option-content' })).toBeInTheDocument()
    expect(screen.getByText(/partial-range/, { selector: '.ant-select-item-option-content' })).toBeInTheDocument()
    expect(screen.getByText(/no-range/, { selector: '.ant-select-item-option-content' })).toBeInTheDocument()
    expect(screen.queryByText(/wrong-model/)).not.toBeInTheDocument()
    expect(screen.queryByText(/disabled-file/)).not.toBeInTheDocument()
    expect(screen.queryByText(/wrong-module/)).not.toBeInTheDocument()
  })
  it('publishes firmware without any hardware or board range', async () => {
    const onOk = vi.fn()
    renderAsAdmin(<FirmwarePublishModal open firmware={{ ...source, hardware_versions: [], board_codes: [] }} onOk={onOk} onCancel={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: /发.*布/ }))
    expect(onOk).not.toHaveBeenCalled()
    fireEvent.change(screen.getByPlaceholderText(/SN001/), { target: { value: 'A，B,A' } })
    fireEvent.click(screen.getByRole('button', { name: /发.*布/ }))
    expect(onOk).toHaveBeenCalledWith({ rollout_percent: 100, rollout_type: 'device', rollout_targets: 'A,B', rollback_to_firmware_id: null })
    expect(screen.queryByText('未配置板卡范围')).not.toBeInTheDocument()
  })
  it('preserves a paused rollout when editing an existing release', async () => {
    const onOk = vi.fn()
    renderAsAdmin(<FirmwarePublishModal open firmware={{ ...source, release_status: 'published', rollout_percent: 0, rollout_type: 'all' }} onOk={onOk} onCancel={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: /发.*布/ }))
    expect(onOk).toHaveBeenCalledWith(expect.objectContaining({ rollout_percent: 0, rollout_type: 'all' }))
  })
})
