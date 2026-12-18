import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Alert, App, Button, Card, Empty, InputNumber, List, Modal, Popconfirm, Space, Spin, Table, Tag, Typography } from 'antd'
import { isAxiosError } from 'axios'
import QueryErrorAlert, { formatQueryError } from '@/components/QueryErrorAlert'
import useTranslation from '@/hooks/useTranslation'
import { deviceApi } from '@/services/deviceApi'
import type { ControlOverride, EnergyAdvice, EnergyPeriod, EnergySchedule, EnergyScheduleRun } from '@/services/deviceApi'
import { queryKeys } from '@/utils/queryKeys'
import { formatInTimezone } from '@/utils/timezone'
import EnergyScheduleEditor, { isEnergyAction, isEnergyWindow, newEnergyPeriodId, validateEnergySchedule } from './EnergyScheduleEditor'

type Suggestion = EnergyAdvice['suggestions'][number]

function suggestionPeriod(suggestion: Suggestion, timeZone: string): EnergyPeriod | null {
  const start = formatInTimezone(suggestion.start_at, timeZone, 'HH:mm')
  const end = formatInTimezone(suggestion.end_at, timeZone, 'HH:mm')
  const date = formatInTimezone(suggestion.start_at, timeZone, 'YYYY-MM-DD')
  const endDate = formatInTimezone(suggestion.end_at, timeZone, 'YYYY-MM-DD')
  const nextDay = Date.parse(`${date}T00:00:00Z`) + 86_400_000
  if (!isEnergyWindow(suggestion.action) || !(Date.parse(suggestion.start_at) > Date.now()) || !Number.isFinite(nextDay)) return null
  if (!(end > start && date === endDate) && !(end < start && new Date(nextDay).toISOString().slice(0, 10) === endDate)) return null
  return {
    action: suggestion.action, date, start, end,
    target_soc_pct: suggestion.target_soc_pct,
    reserve_soc_pct: suggestion.reserve_soc_pct,
    max_charge_kw: suggestion.action === 'ac_charge' ? suggestion.max_charge_kw : undefined,
  }
}

export default function StrategyTab({ sn }: { sn: string }) {
  return <StrategyView key={sn} sn={sn} />
}

function StrategyView({ sn }: { sn: string }) {
  const { t, hasTranslation } = useTranslation()
  const { message, modal } = App.useApp()
  const cache = useQueryClient()
  const [draft, setDraft] = useState<EnergySchedule>()
  const [pauseMinutes, setPauseMinutes] = useState<number | null>(60)
  const [pauseOpen, setPauseOpen] = useState(false)
  const planKey = queryKeys.devices.energySchedule(sn)
  const adviceKey = [...planKey, 'advice']
  const overridesKey = queryKeys.devices.controlOverrides(sn)
  const label = (key: string, params?: Record<string, string | number>) => t(`energySchedule.${key}`, params)
  const textForCode = (code?: string) => code && (hasTranslation(`energySchedule.${code}`) ? label(code) : code)
  const actionLabel = (action: string) => isEnergyAction(action) ? label(action) : action

  const plan = useQuery({
    queryKey: planKey,
    queryFn: async () => (await deviceApi.getEnergySchedule(sn)).data.data,
    refetchOnWindowFocus: true,
    refetchInterval: 30_000,
  })
  const advice = useQuery({
    queryKey: adviceKey,
    queryFn: async () => (await deviceApi.getEnergyAdvice(sn)).data.data,
  })
  const runs = useQuery({
    queryKey: [...planKey, 'runs'],
    queryFn: async () => (await deviceApi.getEnergyScheduleRuns(sn)).data.data,
    refetchInterval: 30_000,
  })
  const overrides = useQuery({
    queryKey: overridesKey,
    queryFn: async () => (await deviceApi.getControlOverrides(sn)).data.data,
    refetchInterval: 30_000,
  })
  const schedule = draft ?? plan.data
  const next = plan.data?.enabled && !plan.error ? plan.data.next_action : undefined
  const pausedAtNext = next && overrides.data?.some((item) => item.domain === 'schedule' &&
    item.value?.paused === true && Date.parse(item.expires_at) > Date.parse(next.at))
  const timeZone = schedule?.timezone || 'Asia/Shanghai'
  const localTime = (value: string) => value ? formatInTimezone(value, timeZone, 'YYYY-MM-DD HH:mm') : '—'

  const save = useMutation({
    mutationFn: async ({ revision, timezone, enabled, periods, settings }: EnergySchedule) => {
      const response = await deviceApi.updateEnergySchedule(sn, { timezone: timezone.trim(), enabled, periods, settings }, revision)
      if (!response.data.data) throw new Error(label('invalidPlan'))
      return response.data.data
    },
    onSuccess: (result) => {
      cache.setQueryData<EnergySchedule>(planKey, result)
      setDraft(undefined)
      message.success(label('saved'))
      void cache.invalidateQueries({ queryKey: adviceKey })
    },
  })
  const pause = useMutation({
    mutationFn: (minutes: number) => deviceApi.pauseEnergySchedule(sn, new Date(Date.now() + minutes * 60_000).toISOString()),
    onSuccess: () => {
      setPauseOpen(false)
      void cache.invalidateQueries({ queryKey: overridesKey })
    },
    onError: (error) => message.error(formatQueryError(error)),
  })
  const resume = useMutation({
    mutationFn: (id: number) => deviceApi.deleteControlOverride(sn, id),
    onSuccess: () => cache.invalidateQueries({ queryKey: overridesKey }),
    onError: (error) => message.error(formatQueryError(error)),
  })

  const conflict = isAxiosError<{ code?: number }>(save.error) &&
    (save.error.response?.status === 409 || save.error.response?.data?.code === 409)

  async function reloadPlan() {
    const result = await plan.refetch()
    if (result.isSuccess) {
      setDraft(undefined)
      save.reset()
    }
  }

  function savePlan() {
    if (!draft || !plan.data?.can_edit) return
    const error = validateEnergySchedule(draft)
    if (error) {
      message.error(label(error))
      return
    }
    const baseline = plan.data
    const shutdowns = (value: EnergySchedule) => value.periods.filter((period) => period.action === 'ac_off')
    if (draft.enabled && shutdowns(draft).length && (
      !baseline.enabled || baseline.timezone !== draft.timezone || JSON.stringify(shutdowns(draft)) !== JSON.stringify(shutdowns(baseline))
    )) {
      modal.confirm({
        title: label('offTitle'), content: label('offConfirm'), okButtonProps: { danger: true },
        onOk: () => save.mutateAsync(draft).catch(() => undefined),
      })
      return
    }
    save.mutate(draft)
  }

  function addSuggestion(period: EnergyPeriod) {
    if (!schedule?.can_edit) return
    setDraft({ ...schedule, periods: [...schedule.periods, { ...period, id: newEnergyPeriodId() }] })
  }

  return (
    <Space size="middle" direction="vertical" style={{ width: '100%' }}>
      {plan.isPending && <Spin />}
      {plan.error && <QueryErrorAlert error={plan.error} onRetry={() => { void plan.refetch() }} />}
      {save.error && (conflict
        ? <Alert type="warning" showIcon message={label('conflict')} />
        : <QueryErrorAlert error={save.error} />)}
      {next && Date.parse(next.at) > Date.now() && (
        <Alert showIcon type={!next.armed || pausedAtNext ? 'warning' : 'info'}
          message={label('next', {
            time: formatInTimezone(next.at, plan.data!.timezone, 'YYYY-MM-DD HH:mm'),
            zone: plan.data!.timezone, action: actionLabel(next.action),
          })}
          description={!next.armed ? label('notArmed') : pausedAtNext ? label('pausedAtNext') :
            overrides.error ? label('pauseUnknown') : label('scheduledOnly')} />
      )}
      {schedule && (
        <EnergyScheduleEditor schedule={{ ...schedule, can_edit: Boolean(plan.data?.can_edit) }} busy={save.isPending || plan.isPending}
          dirty={Boolean(draft) && !conflict} onReload={conflict ? () => { void reloadPlan() } : undefined} onSave={savePlan}
          onChange={(next) => { if (!conflict) save.reset(); setDraft(next) }} />
      )}

      <Card title={label('advice')} loading={advice.isPending}>
        {advice.error && <QueryErrorAlert error={advice.error} onRetry={() => { void advice.refetch() }} />}
        {advice.data && (
          <Space direction="vertical" size="middle" style={{ width: '100%' }}>
            {advice.data.status === 'limited' && (
              <Alert type="info" showIcon message={label('limited')} description={advice.data.missing_inputs?.map(textForCode).join(' · ')} />
            )}
            <Space wrap>
              {typeof advice.data.forecast_today_kwh === 'number' && <Tag>{label('solarToday', { value: advice.data.forecast_today_kwh.toFixed(1) })}</Tag>}
              {typeof advice.data.backup_hours === 'number' && <Tag>{label('backupHours', { value: advice.data.backup_hours.toFixed(1) })}</Tag>}
              {typeof advice.data.night_soc_pct === 'number' && <Tag>{label('nightSoc', { value: advice.data.night_soc_pct.toFixed(0) })}</Tag>}
              {typeof advice.data.month_saving === 'number' && !!advice.data.month_sample_hours && advice.data.currency &&
                <Tag>{label('monthSaving', { amount: advice.data.month_saving.toFixed(2), currency: advice.data.currency, hours: advice.data.month_sample_hours })}</Tag>}
            </Space>
            {advice.data.ready_at && typeof advice.data.ready_soc_pct === 'number' && (
              <Typography.Text strong>{label('readyGoal', {
                time: localTime(advice.data.ready_at), soc: advice.data.ready_soc_pct,
              })}</Typography.Text>
            )}
            {[...new Set(advice.data.notes ?? [])].map((note) => (
              <Alert key={note} showIcon type={note === 'forecast_covers_need' ? 'info' : 'warning'} message={textForCode(note)} />
            ))}
            {typeof advice.data.estimated_saving === 'number' && (
              <Typography.Text strong>{label('estimate', { amount: advice.data.estimated_saving.toFixed(2), currency: advice.data.currency ?? '' })}</Typography.Text>
            )}
            {advice.data.generated_at && <Typography.Text type="secondary">{localTime(advice.data.generated_at)} – {localTime(advice.data.horizon_end)}</Typography.Text>}
            <List<Suggestion>
              size="small"
              dataSource={advice.data.suggestions ?? []}
              locale={{ emptyText: <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={label('noAdvice')} /> }}
              renderItem={(suggestion) => {
                const period = advice.data?.timezone === timeZone ? suggestionPeriod(suggestion, timeZone) : null
                const supportsAction = plan.data?.capabilities?.some((capability) => capability.action === suggestion.action && capability.available)
                const added = schedule?.periods.some((item) => period && item.date === period.date && item.action === period.action && item.start === period.start && item.end === period.end)
                return (
                  <List.Item extra={period && supportsAction && plan.data?.can_edit && (
                    <Button size="small" disabled={added || save.isPending} onClick={() => addSuggestion(period)}>{label('apply')}</Button>
                  )}>
                    <List.Item.Meta title={actionLabel(suggestion.action)} description={(
                      <Space wrap>
                        <span>{localTime(suggestion.start_at)} – {localTime(suggestion.end_at)}</span>
                        {suggestion.target_soc_pct !== undefined && <Tag>{label('target', { soc: suggestion.target_soc_pct })}</Tag>}
                        {suggestion.reserve_soc_pct !== undefined && <Tag>{label('keepReserve', { soc: suggestion.reserve_soc_pct })}</Tag>}
                        {suggestion.max_charge_kw !== undefined && <Tag>{label('chargePowerCap', { power: suggestion.max_charge_kw })}</Tag>}
                        {textForCode(suggestion.reason_code)}
                      </Space>
                    )} />
                  </List.Item>
                )
              }}
            />
          </Space>
        )}
      </Card>

      <Card title={label('runs')}>
        {runs.error && <QueryErrorAlert error={runs.error} onRetry={() => { void runs.refetch() }} />}
        <Table<EnergyScheduleRun> size="small" loading={runs.isPending} dataSource={runs.data ?? []}
          rowKey={(record) => `${record.action}/${record.scheduled_at}/${record.task_id ?? ''}/${record.status}`}
          scroll={{ x: 560 }} pagination={{ pageSize: 10, hideOnSinglePage: true }}
          locale={{ emptyText: label('noRuns') }} columns={[
            { title: label('scheduledAt'), dataIndex: 'scheduled_at', render: localTime },
            { title: label('action'), dataIndex: 'action', render: actionLabel },
            { title: t('common.status'), dataIndex: 'status', render: (status: string) => <Tag>{textForCode(status)}</Tag> },
            { title: t('deviceDetail.strategy.overrideReason'), dataIndex: 'reason', render: textForCode },
            { title: label('taskId'), dataIndex: 'task_id' },
          ]} />
      </Card>

      <Card title={t('deviceDetail.strategy.overrides')} extra={plan.data?.can_edit && (
        <Button onClick={() => { setPauseOpen(true); setPauseMinutes(60) }}>{label('pause')}</Button>
      )}>
        {overrides.error && <QueryErrorAlert error={overrides.error} onRetry={() => { void overrides.refetch() }} />}
        <Table<ControlOverride> size="small" loading={overrides.isPending} dataSource={overrides.data ?? []} rowKey="id"
          pagination={false} scroll={{ x: 460 }} locale={{ emptyText: t('deviceDetail.strategy.noOverrides') }} columns={[
            { title: t('deviceDetail.strategy.overrideType'), dataIndex: 'domain', render: (domain: string) => domain === 'schedule' ? label('pause') : domain },
            { title: t('deviceDetail.strategy.overrideExpires'), dataIndex: 'expires_at', render: localTime },
            {
              title: t('common.actions'), key: 'actions', render: (_, record) => plan.data?.can_edit && (
                <Popconfirm title={record.domain === 'schedule' ? label('resumeConfirm') : t('deviceDetail.strategy.deleteConfirm')}
                  onConfirm={() => resume.mutateAsync(record.id)}>
                  <Button size="small">{record.domain === 'schedule' ? label('resume') : t('deviceDetail.strategy.deleteOverride')}</Button>
                </Popconfirm>
              ),
            },
          ]} />
      </Card>
      <Modal open={pauseOpen} title={label('pause')} onCancel={() => setPauseOpen(false)} confirmLoading={pause.isPending}
        okButtonProps={{ disabled: !pauseMinutes || pauseMinutes < 1 || pauseMinutes > 1440 }}
        onOk={() => { if (pauseMinutes) pause.mutate(pauseMinutes) }}>
        <Space wrap>
          <span>{label('pauseMinutes')}</span>
          <InputNumber aria-label={label('pauseMinutes')} value={pauseMinutes} min={1} max={1440} precision={0} onChange={setPauseMinutes} />
        </Space>
      </Modal>
    </Space>
  )
}
