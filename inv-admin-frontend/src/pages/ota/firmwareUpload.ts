export function cvteProfile(model?: string, chip?: string) {
  if (chip !== 'dsp') return
  switch (model) {
    case 'PWR2KH12H1':
    case '2KU': return 'cvte2'
    case '3KU': return 'cvte3'
    case '6KU': return 'cvte6p'
    case '12KU': return 'cvte12'
  }
}

export interface FirmwareUploadInput {
  file: File
  model: string
  targetChip: string
  hardwareVersions?: string[]
  boardCodes?: string[]
  cvteMain?: string
  cvteSub?: string
  changelog?: string
}

/**
 * 固件技术元数据以服务端识别结果为准，前端只提交业务选择与文件本体。
 */
export function buildFirmwareUploadFormData(input: FirmwareUploadInput): FormData {
  const hardwareVersions = [...new Set((input.hardwareVersions ?? []).map((v) => v.trim().toUpperCase()).filter(Boolean))]
  const boardCodes = [...new Set((input.boardCodes ?? []).map(v => v.trim()).filter(Boolean))]
  const formData = new FormData()
  formData.append('file', input.file)
  formData.append('model', input.model)
  formData.append('target_chip', input.targetChip)
  const profile = cvteProfile(input.model, input.targetChip)
  if (profile && input.cvteMain && (profile !== 'cvte6p' || input.cvteSub)) {
    const app = profile === 'cvte6p' ? input.cvteMain + '-' + input.cvteSub : input.cvteMain
    formData.append('version', app + '-' + profile)
  }
  if (hardwareVersions.length) formData.append('hardware_versions', JSON.stringify(hardwareVersions))
  if (boardCodes.length) formData.append('board_codes', JSON.stringify(boardCodes))
  formData.append('changelog', input.changelog || '')
  return formData
}
