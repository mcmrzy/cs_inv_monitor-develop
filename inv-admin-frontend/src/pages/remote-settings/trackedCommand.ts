import { deviceApi } from '@/services/deviceApi'
import { getTaskId, uncertainDelivery } from './controlContract'

// A lost acknowledgement may leave a live task. Recover its identifier without
// replaying the control POST. The caller owns polling and user feedback.
export async function sendTrackedCommand(apiSn: string, command: string, params: Record<string, unknown>) {
  try {
    const response = await deviceApi.sendCommand(apiSn, { command, params })
    return { taskId: getTaskId(response.data?.data), uncertain: false }
  } catch (error) {
    const delivery = uncertainDelivery(error)
    if (!delivery) throw error
    return { ...delivery, uncertain: true }
  }
}
