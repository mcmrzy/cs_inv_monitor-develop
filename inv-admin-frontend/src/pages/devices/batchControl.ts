import type { BatchResultRow } from '@/components/BatchResults'
import { commandApi } from '@/services/commandApi'
import { deviceApi } from '@/services/deviceApi'
import { commandErrorDetail, findReceipt, getTaskId } from '../remote-settings/controlContract'
import { commandStage, type CommandRecord } from '../remote-settings/types'

interface BatchReply {
  results?: Record<string, string>
  task_ids?: Record<string, unknown>
  retryable?: Record<string, boolean>
}

export function sentResult(sn: string, action: string, reply?: BatchReply): BatchResultRow {
  const result = reply?.results?.[sn]
  const taskId = getTaskId({ task_id: reply?.task_ids?.[sn] })
  if (result === 'queued') return { sn, action, taskId, state: 'pending', retryable: false }
  if (taskId && result !== 'sent') return { sn, action, taskId, state: 'unknown', detail: result, retryable: false }
  if (result === 'sent') return { sn, action, taskId, state: 'sent' }
  if (!result || typeof result !== 'string') return { sn, action, taskId, state: 'unknown' }
  const retryable = !taskId && reply?.retryable?.[sn] === true
  const state = /离线|offline/i.test(result) ? 'offline'
    : /不支持|unsupported|not supported/i.test(result) ? 'unsupported'
      : retryable || /permission denied|命令校验失败/i.test(result) ? 'failed' : 'unknown'
  return { sn, action, state, taskId, detail: result, retryable }
}

export async function sendBatches(
  sns: string[], command: string, action: string, signal: AbortSignal,
  update: (rows: BatchResultRow[]) => void,
) {
  const targets = [...new Set(sns)]
  const results: BatchResultRow[] = []
  for (let i = 0; i < targets.length && !signal.aborted; i += 50) {
    const chunk = targets.slice(i, i + 50)
    try {
      const res = await commandApi.batchControl({ device_sns: chunk, command, params: {} })
      const reply = res.data?.code === 0 ? res.data.data : undefined
      results.push(...chunk.map((sn) => sentResult(sn, action, reply)))
    } catch (error) {
      // A lost HTTP reply cannot prove that an inverter did not receive the command.
      const detail = commandErrorDetail(error)
      for (const sn of chunk) results.push({ sn, action, state: 'unknown', detail })
      for (const sn of targets.slice(i + 50)) results.push({ sn, action, state: 'not_sent', retryable: true })
      break
    }
    if (!signal.aborted) update(results.slice())
  }
  return results
}

export function canCheckReceipt(row: BatchResultRow) {
  return Boolean(row.taskId && !['applied', 'failed'].includes(row.state))
}

export async function checkReceipts(rows: BatchResultRow[], signal: AbortSignal) {
  const result = [...rows]
  const pending = rows.map((row, index) => ({ row, index })).filter(({ row }) => canCheckReceipt(row))
  for (let i = 0; i < pending.length && !signal.aborted; i += 5) {
    await Promise.all(pending.slice(i, i + 5).map(async ({ row, index }) => {
      try {
        const response = await deviceApi.getCommands(encodeURIComponent(row.sn), { task_id: row.taskId, page_size: 1 })
        const record = findReceipt(response.data?.data?.items as CommandRecord[] | undefined, row.sn, row.taskId)
        if (record) {
          // A pending audit entry exists before transport. It cannot resolve a lost reply.
          const uncertain = row.state === 'unknown' && record.status === 'pending' && commandStage(record) === 'pending'
          const detail = record.result_message || (typeof record.result === 'string' ? record.result : undefined)
          result[index] = {
            ...row, state: uncertain ? 'unknown' : commandStage(record),
            detail: detail || (uncertain ? row.detail : undefined), retryable: false,
          }
        }
      } catch (error) {
        result[index] = { ...row, detail: commandErrorDetail(error), retryable: false }
      }
    }))
  }
  return result
}
