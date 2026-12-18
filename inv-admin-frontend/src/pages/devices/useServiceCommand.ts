import { useEffect, useRef, useState } from 'react'
import { App } from 'antd'
import { useQueryClient } from '@tanstack/react-query'
import { deviceApi } from '@/services/deviceApi'
import useAuthStore from '@/stores/authStore'
import useTranslation from '@/hooks/useTranslation'
import { queryKeys } from '@/utils/queryKeys'
import { controlRealtime, toRtEnvelope } from '../device-detail/energyUtils'
import { canUseCapability, commandErrorDetail, commandReadback, findReceipt, type ControlCapability } from '../remote-settings/controlContract'
import { sendTrackedCommand } from '../remote-settings/trackedCommand'

type ServiceAction = 'restart' | 'query_status' | 'self_test' | 'fault_reset'

export function useServiceCommand() {
  const { t } = useTranslation()
  const { message } = App.useApp()
  const client = useQueryClient()
  const active = useRef(new Map<string, AbortController>())
  const mounted = useRef(true)
  const [busy, setBusy] = useState<Record<string, ServiceAction>>({})

  useEffect(() => {
    mounted.current = true
    const requests = active.current
    return () => {
      mounted.current = false
      requests.forEach((controller) => controller.abort())
      requests.clear()
    }
  }, [])

  async function run(sn: string, command: ServiceAction) {
    if (!mounted.current || active.current.has(sn)) return
    const controller = new AbortController()
    const { signal } = controller
    active.current.set(sn, controller)
    setBusy((prev) => ({ ...prev, [sn]: command }))
    const apiSn = encodeURIComponent(sn)
    const key = `service-command-${sn}`
    const notify = (type: 'warning' | 'success' | 'error' | 'info', text: string) => {
      if (!signal.aborted) message.open({ key, type, content: `${sn} · ${text}`, duration: 5 })
    }
    let dispatched = false
    try {
      const diagnostics = command === 'self_test' || command === 'fault_reset'
      const [access, sample] = await Promise.all([
        deviceApi.getControlCapabilities(apiSn),
        diagnostics ? deviceApi.getRealtime(apiSn) : undefined,
      ])
      if (signal.aborted) return
      const caps = access.data.data as ControlCapability[]
      client.setQueryData(queryKeys.devices.controlCapabilities(sn), caps)
      const cap = caps.find((item) => item.command_code === command)
      if (!canUseCapability(cap, useAuthStore.getState().hasPermission)) {
        notify('warning', t('dev.disabled.' + (cap?.disabled_reason || 'unknown')))
        return
      }
      if (diagnostics && !controlRealtime(toRtEnvelope(sample?.data?.data))) {
        notify('warning', t('dev.diag.noLive'))
        return
      }
      dispatched = true
      const { taskId, uncertain } = await sendTrackedCommand(apiSn, command, {})
      if (signal.aborted) return
      if (!taskId) {
        notify('warning', t('remote.taskIdMissing'))
        return
      }
      notify(uncertain ? 'warning' : 'info', t(uncertain ? 'remote.deliveryTracking' : 'remote.commandTrackingTask', { taskId }))
      const deadline = Date.now() + 35_000
      while (!signal.aborted && Date.now() < deadline) {
        try {
          const response = await deviceApi.getCommands(apiSn, { task_id: taskId, page_size: 1 })
          const record = findReceipt(response.data.data.items, sn, taskId)
          const state = commandReadback(record)
          if (state !== 'pending') {
            const details = state === 'failed' && record?.result_message ? ` · ${record.result_message}` : ''
            notify(state === 'applied' ? 'success' : state === 'failed' ? 'error' : 'warning',
              `${taskId} · ${t('dev.result.' + state)}${details}`)
            return
          }
        } catch (error) {
          const status = (error as { response?: { status?: number } })?.response?.status
          if (status && status >= 400 && status < 500) break
        }
        if (!signal.aborted) await new Promise((resolve) => setTimeout(resolve, 1500))
      }
      notify('warning', `${taskId} · ${t('dev.result.unknown')}`)
    } catch (error) {
      const response = (error as { response?: { data?: { reject_code?: string }; status?: number } })?.response
      if (dispatched && !response?.data?.reject_code && (!response?.status || response.status >= 500)) {
        notify('warning', t('remote.taskIdMissing'))
      } else {
        notify('error', commandErrorDetail(error) || t('deviceDetail.diagnostics.sendFailed'))
      }
    } finally {
      if (!signal.aborted) {
        active.current.delete(sn)
        setBusy((prev) => {
          const next = { ...prev }
          delete next[sn]
          return next
        })
        if (dispatched) void client.invalidateQueries({ queryKey: queryKeys.devices.commands(sn, { page: 1, page_size: 20 }) })
      }
    }
  }
  return { busy, run }
}
