import { describe, it, expect } from 'vitest'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { http, HttpResponse } from 'msw'
import { server } from '@/test/mocks/server'
import { createTestQueryClient, renderAsAdmin, renderWithProviders } from '@/test/test-utils'
import { mockManagerUser } from '@/test/mocks/data'
import SystemConfigPage from './SystemConfig'
import SystemMonitorPage from './SystemMonitor'

// 注意：不要 mock @/utils/timezone —— 页面依赖其模块级 dayjs.extend(utc)

describe('SystemConfigPage', () => {
  it('renders title with five tabs and announcement form by default', async () => {
    renderAsAdmin(<SystemConfigPage />)

    expect(screen.getByText('通知与文档')).toBeInTheDocument()
    await waitFor(() => {
      expect(document.querySelectorAll('.ant-tabs-tab').length).toBe(5)
    })
    expect(screen.getByText('通知')).toBeInTheDocument()
    expect(screen.getByText('域名配置')).toBeInTheDocument()
    expect(screen.getByText('客户端域名迁移')).toBeInTheDocument()
    expect(screen.getByText('帮助文档')).toBeInTheDocument()
    expect(screen.getByText('邮件模板')).toBeInTheDocument()
    // 默认面板：系统公告推送
    expect(screen.getByText('系统公告推送')).toBeInTheDocument()
    expect(screen.getByPlaceholderText('请输入公告标题')).toBeInTheDocument()
    expect(screen.getByText('全部用户（仅超级管理员）')).toBeInTheDocument()
  })

  it('loads domain config into form and saves via system-config API', async () => {
    const patches: Array<Record<string, unknown>> = []
    server.use(
      http.get('/api/v1/admin/system-config', () =>
        HttpResponse.json({
          code: 0,
          message: 'success',
          data: {
            domains: {
              download_base_url: 'https://download.jiuxiaoyw.com',
              frontend_base_url: '',
            },
          },
        }),
      ),
      http.patch('/api/v1/admin/system-config', async ({ request }) => {
        patches.push((await request.json()) as Record<string, unknown>)
        return HttpResponse.json({ code: 0, message: 'success', data: null })
      }),
    )

    renderAsAdmin(<SystemConfigPage />)
    fireEvent.click(screen.getByText('域名配置'))

    const downloadInput = await screen.findByPlaceholderText(/download\.jiuxiaoyw\.com/)
    await waitFor(() => {
      expect(downloadInput).toHaveValue('https://download.jiuxiaoyw.com')
    })

    fireEvent.change(screen.getByPlaceholderText(/www\.jiuxiaoyw\.online/), {
      target: { value: 'https://www.example.com' },
    })
    fireEvent.click(screen.getByRole('button', { name: /保 存|保存/ }))

    await waitFor(() => {
      expect(patches[0]).toEqual({
        domains: {
          download_base_url: 'https://download.jiuxiaoyw.com',
          frontend_base_url: 'https://www.example.com',
        },
      })
    })
  })

  it('keeps unsaved domain edits when the server config refreshes', async () => {
    let reads = 0
    let serverUrl = 'https://initial.example.com'
    server.use(
      http.get('/api/v1/admin/system-config', () => {
        reads++
        return HttpResponse.json({
          code: 0,
          message: 'success',
          data: { domains: { download_base_url: serverUrl, frontend_base_url: '' } },
        })
      }),
    )

    const queryClient = createTestQueryClient()
    renderAsAdmin(<SystemConfigPage />, { queryClient })
    fireEvent.click(screen.getByText('域名配置'))

    const input = await screen.findByPlaceholderText(/download\.jiuxiaoyw\.com/)
    await waitFor(() => expect(input).toHaveValue('https://initial.example.com'))
    fireEvent.change(input, { target: { value: 'https://draft.example.com' } })

    serverUrl = 'https://updated.example.com'
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ['system-config', 'domains'] })
    })
    await waitFor(() => expect(reads).toBeGreaterThanOrEqual(2))
    expect(input).toHaveValue('https://draft.example.com')
  })

  it('sends system announcement to admin push-announcement API', async () => {
    const calls: Array<{ title: string; content: string; target: string }> = []
    server.use(
      http.post('/api/v1/admin/push-announcement', async ({ request }) => {
        calls.push((await request.json()) as { title: string; content: string; target: string })
        return HttpResponse.json({ code: 0, message: 'success', data: null })
      }),
    )

    renderAsAdmin(<SystemConfigPage />)

    fireEvent.change(screen.getByPlaceholderText('请输入公告标题'), { target: { value: '维护通知' } })
    fireEvent.change(screen.getByPlaceholderText('请输入公告内容'), { target: { value: '今晚 02:00 例行维护' } })
    fireEvent.click(screen.getByRole('button', { name: /发送公告/ }))

    await waitFor(() => {
      expect(calls[0]).toEqual({ title: '维护通知', content: '今晚 02:00 例行维护', target: 'all' })
    })
  })

  it('loads help center config from system-config API into form and FAQ list', async () => {
    server.use(
      http.get('/api/v1/admin/system-config', () =>
        HttpResponse.json({
          code: 0,
          message: 'success',
          data: {
            help_center: {
              docs: { device: 'https://docs.example.com/device', app: '', system: '' },
              phone: '400-800-8888',
              faqs: [{ q: '如何绑定设备？', a: '在设备页扫码绑定' }],
            },
          },
        }),
      ),
    )

    renderAsAdmin(<SystemConfigPage />)
    fireEvent.click(screen.getByText('帮助文档'))

    await waitFor(() => {
      expect(screen.getByPlaceholderText('请输入客服电话号码')).toHaveValue('400-800-8888')
    })
    expect(screen.getByText('如何绑定设备？')).toBeInTheDocument()
    expect(screen.getByText('在设备页扫码绑定')).toBeInTheDocument()
  })

  it('renders email template table on email templates tab', async () => {
    server.use(
      http.get('/api/v1/email/templates', () =>
        HttpResponse.json({
          code: 0,
          message: 'success',
          data: [
            {
              template_key: 'invite',
              subject: '邀请加入 CSERGY',
              html_body: '<p>hello</p>',
              enabled: true,
              updated_at: '2026-01-01T00:00:00Z',
            },
          ],
        }),
      ),
    )

    renderAsAdmin(<SystemConfigPage />)

    await screen.findByText('帮助文档')
    fireEvent.click(screen.getByText('邮件模板'))

    // 模板列表渲染
    expect(await screen.findByText('邀请加入 CSERGY')).toBeInTheDocument()
    expect(screen.getByText('invite')).toBeInTheDocument()
    // 测试邮件发送区
    expect(screen.getByPlaceholderText(/邮箱/)).toBeInTheDocument()
  })
})

describe('SystemMonitorPage', () => {
  it('shows a runtime fault while connectivity cards remain healthy', async () => {
    server.use(http.get('/api/v1/admin/runtime-monitor', () => HttpResponse.json({ code: 0, data: {
      checked_at: '2026-10-23T13:00:00Z', errors_status: 'ok', errors_5m: 0,
      events_retained: 0, limited: false, retention_hours: 24, capacity: 1000, groups: [],
      schema: { status: 'degraded', checks: [] },
    } })))
    renderAsAdmin(<SystemMonitorPage />)
    expect(await screen.findByText('发现接口错误或数据库结构异常，请查看“运行异常”')).toBeInTheDocument()
    await waitFor(() => expect(screen.getAllByText('已连接').length).toBe(3))
  })

  it('hides global runtime monitoring and does not request it for organization admins', async () => {
    let reads = 0
    server.use(http.get('/api/v1/admin/runtime-monitor', () => { reads++; return HttpResponse.json({ code: 0, data: {} }) }))
    renderWithProviders(<SystemMonitorPage />, { initialUser: mockManagerUser, initialToken: 'mock-token', initialPermissions: ['admin:manage'] })
    await waitFor(() => expect(screen.getAllByText('已连接').length).toBe(3))
    expect(screen.queryByRole('tab', { name: '运行异常' })).not.toBeInTheDocument()
    expect(reads).toBe(0)
  })

  it('renders title, big screen entry and runtime monitoring tab', async () => {
    renderAsAdmin(<SystemMonitorPage />)

    expect(screen.getByText('系统监控')).toBeInTheDocument()
    await waitFor(() => {
      expect(document.querySelectorAll('.ant-tabs-tab').length).toBe(6)
    })
    // 「系统健康」同时出现在 Tab 与健康面板标题中，用 getAllByText 断言 Tab 存在
    expect(screen.getAllByText('系统健康').length).toBeGreaterThanOrEqual(1)
    expect(screen.getByText('数据管道')).toBeInTheDocument()
    expect(screen.getByText('运营统计')).toBeInTheDocument()
    expect(screen.getByText('系统日志')).toBeInTheDocument()
    // 大屏入口按钮
    expect(screen.getByRole('button', { name: /大屏/ })).toBeInTheDocument()
  })

  it('does not report a healthy Kafka lag or a success rate when samples are missing', async () => {
    server.use(
      http.get('/api/v1/system/pipeline-metrics', () =>
        HttpResponse.json({ code: 0, data: { kafka_lag: null, message_rate: null, commands_success_rate: null, commands_sent: 0 } })),
      http.get('/api/v1/system/pipeline-health', () =>
        HttpResponse.json({ code: 0, data: { summary: { total_devices: 1, online_devices: 1 }, services: {} } })),
      http.get('/api/v1/system/dlq', () =>
        HttpResponse.json({ code: 0, data: { items: [], total: 0, page: 1, page_size: 20 } })),
    )
    renderAsAdmin(<SystemMonitorPage />)
    fireEvent.click(screen.getByText('数据管道'))
    await waitFor(() => expect(screen.getAllByText('暂无有效样本').length).toBeGreaterThanOrEqual(3))
  })

  it('renders system health metrics from admin system-health API', async () => {
    renderAsAdmin(<SystemMonitorPage />)

    // /admin/system-health: cpu=12.5 → 13%, memory=45.2 → 45%
    await waitFor(() => {
      const texts = Array.from(document.querySelectorAll('.ant-progress-text')).map((e) => e.textContent)
      expect(texts).toContain('13%')
      expect(texts).toContain('45%')
    })
    // CPU 使用率面板 + 服务状态（数据库/Redis/MQTT 已连接）
    expect(screen.getByText('CPU使用率')).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getAllByText('已连接').length).toBe(3)
    })
    expect(screen.getByText('1.0.0')).toBeInTheDocument()
  })
})
