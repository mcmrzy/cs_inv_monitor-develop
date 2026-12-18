import { describe, it, expect } from 'vitest'
import { screen, waitFor, fireEvent } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { server } from '@/test/mocks/server'
import { renderAsAdmin, renderWithProviders } from '@/test/test-utils'
import { mockManagerUser } from '@/test/mocks/data'
import { API_BASE } from '@/utils/urls'
import OtaPage from './index'

describe('OtaPage', () => {
  it('uploads with only model, module and file without board registration', async () => {
    let body = ''
    server.use(
      http.get(`${API_BASE}/ota/firmware`, () => HttpResponse.json({ code: 0, data: [{
        id: '901', model: 'L10', target_chip: 'esp', version: '1.0', release_status: 'published', file_size: 123,
        hardware_versions: [], board_codes: [],
      }] })),
      http.post(`${API_BASE}/ota/firmware`, async ({ request }) => {
        body = await request.text()
        return HttpResponse.json({ code: 0, data: { version: '2.0', target_chip: 'esp' } })
      }),
    )
    renderAsAdmin(<OtaPage />, { routerProps: { initialEntries: ['/ota?tab=firmware'] } })
    fireEvent.click(await screen.findByRole('button', { name: /上传固件/ }))
    const dialog = await screen.findByRole('dialog')
    const combos = dialog.querySelectorAll('[role="combobox"]')
    expect(combos).toHaveLength(2)
    fireEvent.mouseDown(combos[0])
    fireEvent.click(await screen.findByText('L10', { selector: '.ant-select-item-option-content' }))
    fireEvent.mouseDown(combos[1])
    fireEvent.click(await screen.findByText('通信采集（ESP）', { selector: '.ant-select-item-option-content' }))
    fireEvent.change(dialog.querySelector('input[type="file"]')!, { target: { files: [new File(['bytes'], 'fw.bin')] } })
    await screen.findByText('fw.bin')
    fireEvent.click(screen.getByRole('button', { name: /确.*定/ }))
    await waitFor(() => expect(body).toContain('name="file"'))
    expect(body).not.toContain('name="board_codes"')
    expect(body).not.toContain('name="hardware_versions"')
    expect(body).toContain('name="model"')
  })
  it('submits the 2KU DSP vendor file with one operator-confirmed APP version', async () => {
    let body = ''
    server.use(
      http.get(`${API_BASE}/ota/firmware`, () => HttpResponse.json({ code: 0, data: [{
        id: '902', model: 'PWR2KH12H1', target_chip: 'esp', version: '0.6.76-modbus-unified',
        release_status: 'published', file_size: 123, hardware_versions: [], board_codes: [],
      }] })),
      http.post(`${API_BASE}/ota/firmware`, async ({ request }) => {
        body = await request.text()
        return HttpResponse.json({ code: 0, data: { version: '1.0.8-cvte2', target_chip: 'dsp' } })
      }),
    )
    renderAsAdmin(<OtaPage />, { routerProps: { initialEntries: ['/ota?tab=firmware'] } })
    fireEvent.click(await screen.findByRole('button', { name: /上传固件/ }))
    const dialog = await screen.findByRole('dialog')
    const combos = dialog.querySelectorAll('[role="combobox"]')
    fireEvent.mouseDown(combos[0])
    fireEvent.click(await screen.findByText('2KU (PWR2KH12H1)', { selector: '.ant-select-item-option-content' }))
    fireEvent.mouseDown(combos[1])
    fireEvent.click(await screen.findByText('计算控制（DSP）', { selector: '.ant-select-item-option-content' }))
    const app = await screen.findByLabelText('目标 APP 版本')
    expect(screen.queryByLabelText('目标次版本')).not.toBeInTheDocument()
    const name = 'PWR_2KH_12H1_A_Release_APP_V1.0.8_EN(1).bin'
    fireEvent.change(dialog.querySelector('input[type="file"]')!, { target: { files: [new File(['bytes'], name)] } })
    await screen.findByText(name)
    fireEvent.change(app, { target: { value: '1.0.8' } })
    fireEvent.click(screen.getByRole('button', { name: /确.*定/ }))
    await waitFor(() => expect(body).toContain('1.0.8-cvte2'))
    expect(body).toContain('PWR2KH12H1')
    expect(body).not.toContain('cvte6p')
  })
  it('uploads one shared panel draft and locks the module to ESP', async () => {
    const uploads: string[] = []
    server.use(http.post(`${API_BASE}/ota/firmware`, async ({ request }) => {
      uploads.push(await request.text())
      return HttpResponse.json({ code: 0, data: { version: '0.6.73-modbus-unified', target_chip: 'esp' } })
    }))
    renderAsAdmin(<OtaPage />, { routerProps: { initialEntries: ['/ota?tab=firmware'] } })
    fireEvent.click(await screen.findByRole('button', { name: /上传固件/ }))
    const dialog = await screen.findByRole('dialog')
    const combos = dialog.querySelectorAll('[role="combobox"]')
    fireEvent.mouseDown(combos[0])
    fireEvent.click(await screen.findByText('视源机型通用固件', { selector: '.ant-select-item-option-content' }))
    expect(combos[1]).toBeDisabled()
    expect(await screen.findByText(/仅支持 ESP 统一版应用/)).toBeInTheDocument()
    fireEvent.change(dialog.querySelector('input[type="file"]')!, { target: { files: [new File(['bytes'], 'panel.bin')] } })
    await screen.findByText('panel.bin')
    fireEvent.click(screen.getByRole('button', { name: /确.*定/ }))
    await waitFor(() => expect(uploads).toHaveLength(1))
    expect(uploads[0]).toContain('KU-MODBUS-UNIFIED')
    expect(uploads[0]).toMatch(/name="target_chip"\s+esp/)
  })
  it('creates a task without hardware profiles while honoring server exclusions', async () => {
    let submitted: unknown
    server.use(
      http.get(`${API_BASE}/ota/firmware`, () => HttpResponse.json({ code: 0, data: [{
        id: '901', model: 'L10', target_chip: 'esp', version: '1.0', release_status: 'published',
        hardware_versions: [], board_codes: [],
      }] })),
      http.get(`${API_BASE}/ota/firmware/901/task-candidates`, () => HttpResponse.json({ code: 0, data: {
        firmware_id: 901, target_chip: 'esp', total: 2, eligible_count: 1, excluded_count: 1,
        items: [
          { sn: 'NO-PROFILE', model: 'L10', current_version: '0.9', eligible: true },
          { sn: 'OUTSIDE-ROLLOUT', model: 'L10', current_version: '0.9', eligible: false, reason: 'firmware_outside_rollout' },
        ],
      } })),
      http.post(`${API_BASE}/ota/tasks`, async ({ request }) => {
        submitted = await request.json()
        return HttpResponse.json({ code: 0, data: { id: 1001 } })
      }),
    )
    renderAsAdmin(<OtaPage />, { routerProps: { initialEntries: ['/ota?tab=tasks'] } })
    fireEvent.click(await screen.findByRole('button', { name: /创建升级任务/ }))
    const dialog = await screen.findByRole('dialog')
    fireEvent.mouseDown(dialog.querySelector('[role="combobox"]')!)
    fireEvent.click(await screen.findByText('L10 · 通信采集 · 1.0', { selector: '.ant-select-item-option-content' }))
    fireEvent.click(screen.getByRole('button', { name: '下一步' }))
    // Ineligible devices stay visible with the verdict the server returned.
    expect(await screen.findByText('NO-PROFILE')).toBeInTheDocument()
    expect(screen.getByText('OUTSIDE-ROLLOUT')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('checkbox', { name: '全选' }))
    expect(await screen.findByText('已选择 1 台设备')).toBeInTheDocument()
    // Excluded rows carry disabled checkboxes, so select-all can never pick them.
    const disabledCheckboxes = screen.getAllByRole('checkbox').filter((box) => (box as HTMLInputElement).disabled)
    expect(disabledCheckboxes.length).toBeGreaterThanOrEqual(1)
    fireEvent.click(screen.getByRole('button', { name: '下一步' }))
    fireEvent.click(screen.getByRole('button', { name: /提\s*交/ }))
    await waitFor(() => expect(submitted).toMatchObject({ firmware_id: 901, device_sns: ['NO-PROFILE'] }))
  })
  it('offers upgrades without a hardware profile or reported current version', async () => {
    server.use(http.get(`${API_BASE}/ota/devices/:sn/firmware-overview`, ({ params }) => HttpResponse.json({
      code: 0, data: {
        device_sn: params.sn, device_model: 'SG-5K-D', hardware_version: '', hardware_state: 'unknown', is_online: true,
        modules: [{ target: 'arm', current_version: '', latest_version: '2.0', latest_firmware_id: 901,
          version_state: 'unreported', update_available: true, compatibility_reason: '',
          supported: true, connected: false, eligible: true, supported_channels: ['remote'] }],
      },
    })))
    renderAsAdmin(<OtaPage />)
    fireEvent.click((await screen.findAllByText('INV20250001'))[0])
    expect(await screen.findByRole('button', { name: /cloud-upload升\s*级/ })).toBeEnabled()
    expect(screen.queryByText('硬件版本未确认')).not.toBeInTheDocument()
  })

  it('lets an administrator publish without board configuration or migration windows', async () => {
    let submitted: unknown
    server.use(
      http.get(`${API_BASE}/ota/firmware`, () => HttpResponse.json({ code: 0, data: [{
        id: '901', model: 'L10', target_chip: 'esp', version: '1.0', release_status: 'draft', file_size: 123,
        hardware_versions: [], created_at: '2026-10-01T00:00:00Z',
      }] })),
      http.post(`${API_BASE}/ota/firmware/901/publish`, async ({ request }) => {
        submitted = await request.json()
        return HttpResponse.json({ code: 0, data: {} })
      }),
    )
    renderAsAdmin(<OtaPage />, { routerProps: { initialEntries: ['/ota?tab=firmware'] } })
    fireEvent.click(await screen.findByRole('button', { name: /发\s*布/ }))
    fireEvent.change(await screen.findByPlaceholderText(/SN001/), { target: { value: 'SN001, SN002 SN001' } })
    fireEvent.click(screen.getAllByRole('button', { name: /发\s*布/ }).slice(-1)[0])
    await waitFor(() => expect(submitted).toMatchObject({ rollout_percent: 100, rollout_type: 'device', rollout_targets: 'SN001,SN002' }))
    expect(screen.queryByRole('button', { name: '配置板卡范围' })).not.toBeInTheDocument()
    expect(screen.queryByText('未配置板卡范围')).not.toBeInTheDocument()
    expect(screen.queryByText('兼容迁移窗口')).not.toBeInTheDocument()
  })
  it('renders five tabs for an admin', async () => {
    renderAsAdmin(<OtaPage />)

    expect(await screen.findByText('设备固件升级')).toBeInTheDocument()
    expect(screen.getByText('设备固件管理')).toBeInTheDocument()
    expect(screen.getByText('升级任务')).toBeInTheDocument()
    expect(screen.getByText('更新记录')).toBeInTheDocument()
    expect(screen.getByText('App版本管理')).toBeInTheDocument()
    expect(document.querySelectorAll('.ant-tabs-tab').length).toBeGreaterThanOrEqual(5)
  })

  it('does not expose package management UI', async () => {
    renderAsAdmin(<OtaPage />)

    await screen.findByText('设备固件升级')
    expect(screen.queryByText('升级包管理')).not.toBeInTheDocument()
    expect(screen.queryByText('创建升级包')).not.toBeInTheDocument()
    expect(screen.queryByText('升级包（上传自动组装）')).not.toBeInTheDocument()
  })

  it('shows device firmware overview on the default device tab', async () => {
    renderAsAdmin(<OtaPage />)

    expect(await screen.findByText('设备固件升级')).toBeInTheDocument()
    // 设备列表来自 devices API
    await waitFor(() => {
      const hasTable = document.querySelector('.ant-table')
      const hasEmpty = document.querySelector('.ant-empty')
      expect(hasTable || hasEmpty).toBeTruthy()
    })
  })

  it('switches to firmware management and lists firmwares with release status', async () => {
    renderAsAdmin(<OtaPage />)

    fireEvent.click(await screen.findByText('设备固件管理'))
    await waitFor(() => {
      const hasTable = document.querySelector('.ant-table')
      expect(hasTable).toBeTruthy()
    })
    // 发布生命周期标签
    expect(await screen.findAllByText('已发布')).not.toHaveLength(0)
  })

  it('switches to upgrade tasks and lists tasks', async () => {
    renderAsAdmin(<OtaPage />)

    fireEvent.click(await screen.findByText('升级任务'))
    await waitFor(() => {
      const hasTable = document.querySelector('.ant-table')
      const hasEmpty = document.querySelector('.ant-empty')
      expect(hasTable || hasEmpty).toBeTruthy()
    })
  })

  it('switches to aggregated update history tab', async () => {
    renderAsAdmin(<OtaPage />)

    fireEvent.click(await screen.findByText('更新记录'))
    await waitFor(() => {
      const hasTable = document.querySelector('.ant-table')
      const hasEmpty = document.querySelector('.ant-empty')
      expect(hasTable || hasEmpty).toBeTruthy()
    })
  })

  it('falls back to device tab when a non-admin lacks ota:view deep link', async () => {
    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view'],
      routerProps: { initialEntries: ['/ota?tab=firmware'] },
    })

    // 无权打开管理 Tab 时应停留在设备固件升级
    expect(await screen.findByText('设备固件升级')).toBeInTheDocument()
    // 管理 Tab 不渲染
    await waitFor(() => {
      expect(screen.queryByText('设备固件管理')).not.toBeInTheDocument()
      expect(screen.queryByText('升级任务')).not.toBeInTheDocument()
    })
  })

  it('does not nest aggregate history under the device firmware tab', async () => {
    let aggregateHistoryRequests = 0
    server.use(
      http.get(`${API_BASE}/ota/history`, () => {
        aggregateHistoryRequests += 1
        return HttpResponse.json({ code: 0, data: { items: [], total: 0 } })
      }),
    )

    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view'],
      routerProps: { initialEntries: ['/ota?tab=deviceFirmware'] },
    })

    // 设备固件升级页不再内嵌「全部更新记录」，聚合历史由独立 Tab 提供
    expect(await screen.findByText('选择设备')).toBeInTheDocument()
    expect(screen.queryByText('全部更新记录')).not.toBeInTheDocument()
    expect(aggregateHistoryRequests).toBe(0)
  })

  it('keeps the tasks tab selected after consuming batch-create query parameters', async () => {
    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view', 'ota:view', 'ota:create'],
      routerProps: { initialEntries: ['/ota?tab=tasks&create=1&sns=INV20250001'] },
    })

    const tasksTab = await screen.findByRole('tab', { name: '升级任务' })
    await waitFor(() => expect(tasksTab).toHaveAttribute('aria-selected', 'true'))
    expect((await screen.findAllByText('创建升级任务')).length).toBeGreaterThan(0)
  })

  it('renders legacy package tasks as generic read-only history', async () => {
    server.use(
      http.get(`${API_BASE}/ota/tasks`, () =>
        HttpResponse.json({
          code: 0,
          data: {
            items: [{
              id: 'legacy-1',
              name: '历史批次',
              task_type: 'package',
              model: 'SG-5K-D',
              target_version: 'V1.0.0',
              status: 'completed',
              execute_mode: 'immediate',
              rollout_percent: 100,
              total_devices: 1,
              success_count: 1,
              failed_count: 0,
              created_at: '2026-01-01T00:00:00Z',
              updated_at: '2026-01-01T00:00:00Z',
            }],
            total: 1,
          },
        }),
      ),
    )

    renderAsAdmin(<OtaPage />, {
      routerProps: { initialEntries: ['/ota?tab=tasks'] },
    })

    expect(await screen.findByText('历史任务')).toBeInTheDocument()
    expect(screen.queryByText('升级包')).not.toBeInTheDocument()
  })

  it('uses devices:control rather than ota permissions for device upgrade actions', { timeout: 30_000 }, async () => {
    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view', 'devices:control'],
    })

    fireEvent.click((await screen.findAllByText('INV20250001'))[0])
    expect(await screen.findByRole('button', { name: /升级/ })).toBeInTheDocument()
    await screen.findByText('系统主控')
    expect(screen.getAllByRole('button', { name: /回退/ }).length).toBeGreaterThan(0)
  })

  it('does not accept ota:control as device-scoped control permission', async () => {
    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view', 'ota:control'],
    })

    fireEvent.click((await screen.findAllByText('INV20250001'))[0])
    await screen.findByText('固件概览')
    expect(screen.queryByRole('button', { name: '升级' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /回退/ })).not.toBeInTheDocument()
  })

  it('hides remote upgrade actions when backend eligibility is false', async () => {
    server.use(
      http.get(`${API_BASE}/ota/devices/:sn/firmware-overview`, ({ params }) =>
        HttpResponse.json({
          code: 0,
          data: {
            device_sn: String(params.sn),
            device_model: 'SG-5K-D',
            is_online: true,
            modules: [{
              target: 'arm',
              current_version: '1.0.0',
              latest_firmware_id: 301,
              latest_version: '1.1.0',
              version_state: 'outdated',
              update_available: true,
              supported: true,
              connected: true,
              eligible: false,
              supported_channels: ['remote'],
              changelog: '',
            }],
          },
        }),
      ),
    )

    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view', 'devices:control'],
    })

    fireEvent.click((await screen.findAllByText('INV20250001'))[0])
    await screen.findByText('固件概览')
    expect(screen.queryByRole('button', { name: '升级' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: '全部升级' })).not.toBeInTheDocument()
  })

  it('shows name, model, serial number and hardware version in the selected device card', async () => {
    server.use(
      http.get(`${API_BASE}/devices`, () =>
        HttpResponse.json({
          code: 0,
          data: {
            items: [{
              id: '1',
              sn: 'DETAIL-SN-001',
              alias: '屋顶逆变器',
              model: 'SG-5K-D',
              hardware_version: 'HW-2.0',
              status: 1,
            }],
            total: 1,
          },
        }),
      ),
    )

    renderWithProviders(<OtaPage />, {
      initialUser: mockManagerUser,
      initialToken: 'mock-jwt-token',
      initialPermissions: ['devices:view'],
    })

    fireEvent.click(await screen.findByText('屋顶逆变器'))
    expect((await screen.findAllByText('设备名称')).length).toBeGreaterThan(0)
    expect(screen.getByText('硬件版本')).toBeInTheDocument()
    expect(screen.getAllByText('DETAIL-SN-001').length).toBeGreaterThan(0)
    expect(screen.getAllByText('HW-2.0').length).toBeGreaterThan(0)
  })

  // 回归：左侧设备列表曾按 device.status === 'online' 字符串比较，而 /devices 下发的是
  // 数字 0/1/2，恒为 false，导致列表里每台设备都显示「离线」而右侧详情显示「在线」。
  it('renders numeric device status as online/fault/offline in the device picker', async () => {
    server.use(
      http.get(`${API_BASE}/devices`, () =>
        HttpResponse.json({
          code: 0,
          data: {
            items: [
              { id: '1', sn: 'ONLINE-SN-001', model: 'SG-5K-D', status: 1 },
              { id: '2', sn: 'FAULT-SN-002', model: 'SG-5K-D', status: 2 },
              { id: '3', sn: 'OFFLINE-SN-003', model: 'SG-5K-D', status: 0 },
            ],
            total: 3,
          },
        }),
      ),
    )

    renderAsAdmin(<OtaPage />)

    await screen.findByText('ONLINE-SN-001')
    expect(screen.getByText('在线')).toBeInTheDocument()
    // 2=故障 仍属在线设备，必须与纯离线区分开
    expect(screen.getByText('故障')).toBeInTheDocument()
    expect(screen.getByText('离线')).toBeInTheDocument()
  })

  // 发布 App 版本改为直接上传 APK：版本号/包名/体积/SHA-256 由服务端解析，
  // 前端不得再提交这些字段（否则又会与安装包本体不一致）。
  it('publishes an app version by uploading the APK without manual metadata', async () => {
    let rawBody = ''
    let requestSeen = false
    server.use(
      http.get(`${API_BASE}/ota/app/versions`, () =>
        HttpResponse.json({ code: 0, message: 'success', data: [] }),
      ),
      http.post(`${API_BASE}/ota/app/versions`, async ({ request }) => {
        requestSeen = true
        rawBody = await request.text()
        return HttpResponse.json({
          code: 0,
          message: 'success',
          data: { id: 1, version_name: '1.0.9', version_code: 10, package_name: 'com.csergy.app1' },
        })
      }),
    )

    renderAsAdmin(<OtaPage />)

    fireEvent.click(await screen.findByText('App版本管理'))
    const openButton = await screen.findByRole('button', { name: /上传安装包/ })
    fireEvent.click(openButton)

    // antd Modal 通过 portal 挂在 document.body 上，不在 render 容器内
    let fileInput: HTMLInputElement | null = null
    await waitFor(() => {
      fileInput = document.querySelector('.ant-modal input[type="file"]')
      expect(fileInput).toBeTruthy()
    })
    const apk = new File(['apk-bytes'], 'app-release.apk', {
      type: 'application/vnd.android.package-archive',
    })
    fireEvent.change(fileInput as unknown as HTMLInputElement, { target: { files: [apk] } })
    // 选中的安装包出现在上传列表中，说明 beforeUpload 已接管文件
    expect(await screen.findByText('app-release.apk')).toBeInTheDocument()

    fireEvent.click(await screen.findByRole('button', { name: '上传并暂停发布' }))

    await waitFor(() => {
      expect(requestSeen).toBe(true)
    })

    // 直接断言 multipart 原始报文包含哪些字段，避免依赖运行时 FormData 解析
    expect(rawBody).toContain('name="file"')
    expect(rawBody).toContain('name="platform"')
    expect(rawBody).toMatch(/name="rollout_percentage"\r?\n\r?\n0\r?\n/)
    // 这些字段必须由服务端从 APK 解析，前端不得提交
    for (const field of ['version_code', 'version_name', 'download_url', 'file_size', 'file_sha256', 'file_md5']) {
      expect(rawBody).not.toContain(`name="${field}"`)
    }
    // 本用例渲染整页 OTA（ProTable + 多个 antd 组件）并跨 portal 操作弹窗，
    // CI 带 v8 覆盖率运行时明显慢于本地，需显式放宽超时（默认 5s 会误判超时）。
  }, 30_000)
})
