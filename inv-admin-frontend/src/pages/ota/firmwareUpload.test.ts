import { describe, expect, it } from 'vitest'
import { buildFirmwareUploadFormData } from './firmwareUpload'

describe('buildFirmwareUploadFormData', () => {
  it('binds both PCS versions only to 6KU DSP uploads', () => {
    const input = { file: new File(['pcs'], 'InvertProject_EN.bin'), model: '6KU', targetChip: 'dsp', cvteMain: '1.1.9', cvteSub: '1.1.18' }
    expect(buildFirmwareUploadFormData(input).get('version')).toBe('1.1.9-1.1.18-cvte6p')
    expect(buildFirmwareUploadFormData({ ...input, targetChip: 'esp' }).has('version')).toBe(false)
  })
  it.each([['2KU', '2'], ['PWR2KH12H1', '2'], ['3KU', '3'], ['12KU', '12']])('binds %s to its own single APP version', (model, suffix) => {
    const input = { file: new File(['pcs'], 'InvertProject_EN.bin'), model, targetChip: 'dsp', cvteMain: '1.0.8', cvteSub: '2.0.0' }
    expect(buildFirmwareUploadFormData(input).get('version')).toBe('1.0.8-cvte' + suffix)
    expect(buildFirmwareUploadFormData({ ...input, targetChip: 'esp' }).has('version')).toBe(false)
  })
  it('uploads explicit board codes without requiring a legacy hardware range', () => {
    const body = buildFirmwareUploadFormData({ file: new File(['x'], 'x.bin'), model: 'L10', targetChip: 'dsp', hardwareVersions: [], boardCodes: ['dsp-A', 'dsp-A'] } as any)
    expect(JSON.parse(String(body.get('board_codes')))).toEqual(['dsp-A'])
    expect(body.has('hardware_versions')).toBe(false)
  })
  it('leaves version, size and hashes to the backend', () => {
    const body = buildFirmwareUploadFormData({
      file: new File(['firmware'], 'CSL10_6.2K_arm_1.2.3.bin'),
      model: 'CSL10-6K2',
      targetChip: 'arm',
      hardwareVersions: ['HW-1', 'HW-2'],
      changelog: '稳定性优化',
    })

    expect(body.get('file')).toBeInstanceOf(File)
    expect(body.get('model')).toBe('CSL10-6K2')
    expect(body.get('target_chip')).toBe('arm')
    expect(JSON.parse(String(body.get('hardware_versions')))).toEqual(['HW-1', 'HW-2'])
    for (const field of ['version', 'file_size', 'file_sha256', 'file_md5']) {
      expect(body.has(field)).toBe(false)
    }
  })
  it('uploads without any hardware or board range', () => {
    const body = buildFirmwareUploadFormData({
      file: new File(['x'], 'x.bin'), model: 'L10', targetChip: 'esp',
    })
    expect(body.get('model')).toBe('L10')
    expect(body.get('target_chip')).toBe('esp')
    expect(body.has('hardware_versions')).toBe(false)
    expect(body.has('board_codes')).toBe(false)
  })
})
