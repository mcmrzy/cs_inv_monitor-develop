import { afterEach, describe, expect, it, vi } from 'vitest'
import { http, HttpResponse } from 'msw'
import { server } from '@/test/mocks/server'
import { checkReceipts, sendBatches, sentResult } from './batchControl'
import { resultCsv } from '@/components/BatchResults'
import { controlRealtime, toRtEnvelope } from '../device-detail/energyUtils'
import { commandApi } from '@/services/commandApi'
import { canUseCapability, commandReadback } from '../remote-settings/controlContract'
import { commandRecordPresentation } from '../remote-settings/types'

describe('device management operations', () => {
  afterEach(() => vi.restoreAllMocks())

  it('serializes the backend sns field and keeps per-device errors', async () => {
    let body: unknown
    server.use(http.post('/api/v1/devices/batch/control', async ({ request }) => {
      body = await request.json()
      return HttpResponse.json({ code: 0, data: { results: { A: 'sent', B: 'permission denied' }, task_ids: { A: '1' } } })
    }))
    const res = await commandApi.batchControl({ device_sns: ['A', 'B'], command: 'query_status', params: {} })
    expect(body).toEqual({ sns: ['A', 'B'], command: 'query_status', params: {} })
    expect(res.data.data.results.B).toBe('permission denied')
  })

  it('splits and deduplicates targets, and never retries an uncertain transmission', async () => {
    const chunks: string[][] = []
    server.use(http.post('/api/v1/devices/batch/control', async ({ request }) => {
      const { sns } = await request.json() as { sns: string[] }
      chunks.push(sns)
      return HttpResponse.json({ code: 0, data: { results: { A0: 'sent', A1: 'offline' }, task_ids: { A0: 't' }, retryable: { A1: true } } })
    }))
    const sns = Array.from({ length: 101 }, (_, index) => 'A' + index)
    const results = await sendBatches([...sns, 'A0'], 'restart', 'Restart', new AbortController().signal, vi.fn())
    expect(chunks.map((chunk) => chunk.length)).toEqual([50, 50, 1])
    expect(results).toHaveLength(101)
    expect(results[0]).toMatchObject({ state: 'sent', taskId: 't' })
    expect(results[1]).toMatchObject({ state: 'offline', retryable: true })
    expect(results[2].state).toBe('unknown')
    expect(results.filter((row) => row.retryable)).toHaveLength(1)
    expect(sentResult('X', 'restart', { results: { X: 'error' }, task_ids: { X: '7' }, retryable: { X: true } }).retryable).toBe(false)
  })

  it('keeps a lost reply unknown until the same task gets an actual receipt', async () => {
    const signal = new AbortController().signal
    const row = sentResult('B', 'query', { results: { B: 'delivery unknown' }, task_ids: { B: 'second' } })
    let applied = false
    server.use(http.get('/api/v1/devices/by-sn/B/commands', ({ request }) => {
      expect(new URL(request.url).searchParams.get('task_id')).toBe('second')
      const item = applied
        ? { task_id: 'second', status: 'success', data: { stage: 'applied' } }
        : { task_id: 'second', status: 'pending', result: '排队结果未知' }
      return HttpResponse.json({ code: 0, data: { items: [item], total: 1, page: 1, page_size: 1 } })
    }))
    const pending = await checkReceipts([row], signal)
    expect(pending[0]).toMatchObject({ state: 'unknown', detail: '排队结果未知', retryable: false })
    applied = true
    expect((await checkReceipts(pending, signal))[0]).toMatchObject({ state: 'applied', taskId: 'second', retryable: false })
  })

  it('quotes CSV fields and protects spreadsheet users from formula evaluation', () => {
    expect(resultCsv([['=1+2', 'a"b']])).toContain('"\'=1+2","a""b"')
  })

  it('rejects offline, stale, missing and future samples for control', () => {
    const now = Date.now()
    for (const stamp of [null, now - 7 * 60_000, now + 10_000]) {
      expect(controlRealtime(toRtEnvelope({ online: true, data_time: stamp }), now)).toBeNull()
    }
    expect(controlRealtime(toRtEnvelope({ online: false, data_time: now }), now)).toBeNull()
    expect(controlRealtime(toRtEnvelope({ online: true, data_time: now, realtime: { ac_on: false } }), now)).toEqual({ ac_on: false })
  })

  it('respects a device-specific execution restriction even for permitted operators', () => {
    const cap = { command_code: 'query_config', is_enabled: true }
    expect(canUseCapability(cap, () => true)).toBe(true)
    expect(canUseCapability({ ...cap, can_execute: false }, () => true)).toBe(false)
  })

  it('does not treat legacy success as confirmed or wait indefinitely', () => {
    expect(commandRecordPresentation({ status: 'success' }).color).toBe('warning')
    expect(commandReadback({ status: 'success', task_id: '1', command_code: 'restart', created_at: '' })).toBe('unknown')
  })
})

it('distinguishes queued and uncertain delivery from sent and never retries either', () => {
  const reply = { results: { A: 'queued', B: '设备离线，排队结果未知' }, task_ids: { A: 'first', B: 'second' } }
  expect(sentResult('A', 'query', reply)).toMatchObject({ taskId: 'first', state: 'pending', retryable: false })
  expect(sentResult('B', 'query', reply)).toMatchObject({ taskId: 'second', state: 'unknown', retryable: false })
})
