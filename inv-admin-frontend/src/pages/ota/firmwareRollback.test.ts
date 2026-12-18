import { describe, expect, it } from 'vitest'
import { isStableRollbackTarget, type RollbackResource } from './firmwarePresentation'

describe('firmware rollback', () => {
  const stable: RollbackResource = {
    id: 11, model: 'model', target_chip: 'arm', version: '1.0',
    release_status: 'published', rollout_type: 'all', rollout_percent: 100,
  }

  it('allows a public build for the selected device module', () => {
    expect(isStableRollbackTarget(stable, 'ARM', '2.0', 12)).toBe(true)
  })

  it.each([
    { rollout_type: 'device' }, { rollout_type: undefined }, { rollout_percent: 0 },
    { rollout_percent: 99 }, { rollout_percent: undefined }, { release_status: 'draft' },
    { target_chip: 'esp' }, { id: '12' }, { version: '2.0' }, { id: 0 },
  ])('excludes unavailable or already installed builds %o', (patch) => {
    expect(isStableRollbackTarget({ ...stable, ...patch }, 'arm', '2.0', 12)).toBe(false)
  })
})
