import { describe, expect, it } from 'vitest'
import type { DeviceUpgrade } from '@/types'
import { otaResults } from './otaResults'

function upgrade(sn: string, status: string, firmware = 9): DeviceUpgrade {
  return { device_sn: sn, firmware_id: firmware, target_chip: 'esp', firmware_version: 'v2', status, error_message: '' } as DeviceUpgrade
}

describe('OTA batch results', () => {
  it('only retries confirmed failed rows with one distinct task target', () => {
    const input = ['success', 'failed', 'pending', 'timeout', 'unexpected'].map((status) => upgrade(status, status))
    const result = otaResults(input, 12)
    expect(result.rows.map((r) => r.state)).toEqual(['applied', 'failed', 'pending', 'timeout', 'unknown'])
    expect(result.rows.filter((r) => r.retryable).map((r) => r.sn)).toEqual(['failed'])
    expect(result.firmwareID).toBe(9)
    expect(otaResults([...input, upgrade('other', 'failed', 10)], 12).firmwareID).toBeNull()
    expect(otaResults([...input, upgrade('failed', 'failed')], 12).firmwareID).toBeNull()
  })
})
