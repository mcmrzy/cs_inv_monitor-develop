import { DeleteOutlined, PlusOutlined } from '@ant-design/icons'
import { Alert, Button, Card, Checkbox, Col, Empty, Form, Input, InputNumber, Row, Select, Space, Switch, Tag } from 'antd'
import useTranslation from '@/hooks/useTranslation'
import type { EnergyAction, EnergyPeriod, EnergySchedule, EnergyScheduleSettings, EnergySmartChargeSettings } from '@/services/deviceApi'

export const energyDays = [1, 2, 3, 4, 5, 6, 7]
const energyActions: EnergyAction[] = ['ac_on', 'ac_off', 'ac_charge', 'battery_discharge']
const scheduleTime = /^(?:[01]\d|2[0-3]):[0-5]\d$/
const endTime = (value: string) => scheduleTime.test(value) || value === '24:00'
const minuteOfDay = (value: string) => Number(value.slice(0, 2)) * 60 + Number(value.slice(3, 5))
const validSOC = (value?: number) => value !== undefined && Number.isInteger(value) && value >= 1 && value <= 100

export const isEnergyAction = (action?: string): action is EnergyAction =>
  energyActions.includes(action as EnergyAction)

export const isEnergyWindow = (action?: string) => action === 'ac_charge' || action === 'battery_discharge'

export function newEnergyPeriodId() {
  return globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
}

export function validateEnergySchedule(schedule: EnergySchedule) {
  try {
    new Intl.DateTimeFormat('en', { timeZone: schedule.timezone })
  } catch {
    return 'invalidPlan'
  }
  if (schedule.periods.some((period) => isEnergyAction(period.action) && (
    !scheduleTime.test(period.start ?? '') ||
    (period.date ? !/^\d{4}-\d{2}-\d{2}$/.test(period.date) : !period.days?.length) ||
    (isEnergyWindow(period.action) && (!endTime(period.end ?? '') || period.start === period.end ||
      (period.start === '00:00' && period.end === '24:00') ||
      !validSOC(period.action === 'ac_charge' ? period.target_soc_pct : period.reserve_soc_pct)))
  ))) return 'invalidPlan'

  const tariff = schedule.settings?.tariff
  if (tariff && (!/^[A-Z]{3}$/.test(tariff.currency) || !tariff.bands.length || tariff.bands.some((band) => (
    !scheduleTime.test(band.start) || !endTime(band.end) ||
    band.end === band.start || !Number.isFinite(band.price) || band.price < 0 || band.price > 10000
  )))) return 'invalidTariff'
  if (tariff) {
    const minutes = new Set<number>()
    for (const band of tariff.bands) {
      const start = minuteOfDay(band.start)
      const end = minuteOfDay(band.end)
      for (let minute = start; minute < (end < start ? end + 1440 : end); minute++) {
        if (minutes.has(minute % 1440)) return 'invalidTariff'
        minutes.add(minute % 1440)
      }
    }
    if (minutes.size !== 1440) return 'invalidTariff'
  }

  const smartCharge = schedule.settings?.smart_charge
  if (smartCharge && (
    !scheduleTime.test(smartCharge.ready_by) || !scheduleTime.test(smartCharge.grid_start) ||
    !endTime(smartCharge.grid_end) || smartCharge.grid_start === smartCharge.grid_end ||
    !validSOC(smartCharge.minimum_soc_pct) || !Number.isFinite(smartCharge.max_charge_kw) ||
    smartCharge.max_charge_kw < 0.01 || smartCharge.max_charge_kw > 1000
  )) return 'invalidSmartCharge'

  return null
}

interface EditorProps {
  schedule: EnergySchedule
  onChange: (schedule: EnergySchedule) => void
  onSave: () => void
  onReload?: () => void
  busy: boolean
  dirty: boolean
}

export default function EnergyScheduleEditor({ schedule, onChange, onSave, onReload, busy, dirty }: EditorProps) {
  const { t, lang } = useTranslation()
  const options = energyActions.map((action) => {
    const capability = schedule.capabilities?.find((item) => item.action === action)
    return { value: action, label: t(`energySchedule.${action}`), available: capability?.available === true }
  })
  const firstAction = options.find((option) => option.available)?.value ?? 'ac_charge'
  const label = (key: string, params?: Record<string, string | number>) => t(`energySchedule.${key}`, params)

  function changePeriod(index: number, patch: Partial<EnergyPeriod>) {
    onChange({ ...schedule, periods: schedule.periods.map((period, i) => i === index ? { ...period, ...patch } : period) })
  }

  function changeAction(index: number, action: EnergyAction) {
    const period = schedule.periods[index]
    changePeriod(index, {
      action,
      mode: undefined,
      target_soc_pct: action === 'ac_charge' ? period.target_soc_pct : undefined,
      max_charge_kw: action === 'ac_charge' ? period.max_charge_kw : undefined,
      reserve_soc_pct: action === 'battery_discharge' ? period.reserve_soc_pct : undefined,
      end: isEnergyWindow(action) ? period.end ?? '08:00' : undefined,
    })
  }

  function removePeriod(index: number) {
    onChange({ ...schedule, periods: schedule.periods.filter((_, i) => i !== index) })
  }

  function addPeriod(action: EnergyAction) {
    onChange({ ...schedule, periods: [...schedule.periods, {
      id: newEnergyPeriodId(), action, start: '00:00', end: isEnergyWindow(action) ? '06:00' : undefined, days: energyDays,
    }] })
  }

  const weekday = new Intl.DateTimeFormat(lang === 'zh' ? 'zh-CN' : 'en', { weekday: 'short', timeZone: 'UTC' })
  const dayOptions = energyDays.map((value) => ({ value, label: weekday.format(Date.UTC(2024, 0, value)) }))

  return (
    <Card title={label('title')}>
      {!schedule.can_edit && <Alert type="info" message={label('permission')} showIcon style={{ marginBottom: 16 }} />}
      <Form layout="vertical" disabled={!schedule.can_edit || busy}>
        <Row gutter={16} align="middle">
          <Col xs={24} sm={10}>
            <Form.Item label={label('timezone')}>
              <Input aria-label={label('timezone')} value={schedule.timezone} placeholder={label('timezoneExample')}
                onChange={(event) => onChange({ ...schedule, timezone: event.target.value })} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={14}>
            <Form.Item label={label('enabled')}>
              <Switch aria-label={label('enabled')} checked={schedule.enabled} onChange={(enabled) => onChange({ ...schedule, enabled })} />
            </Form.Item>
          </Col>
        </Row>
        <Space size="middle" direction="vertical" style={{ width: '100%' }}>
          {schedule.periods.length === 0 && <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={label('emptyPlan')} />}
          {schedule.periods.map((period, index) => {
            const option = options.find(({ value }) => value === period.action)
            const window = isEnergyWindow(period.action)
            return (
              <Card key={period.id ?? index} size="small"
                title={option?.label ?? period.mode ?? period.action ?? label('legacy')}
                extra={schedule.can_edit && <Button type="text" danger icon={<DeleteOutlined />} aria-label={t('common.delete')} onClick={() => removePeriod(index)} />}>
                {!option && <Alert type="warning" message={label('legacy')} showIcon style={{ marginBottom: 12 }} />}
                {option && !option.available && <Alert type="info" message={label('unavailable')} showIcon style={{ marginBottom: 12 }} />}
                <Row gutter={12}>
                  <Col xs={24} sm={10} md={8}>
                    <Form.Item label={label('action')}>
                      <Select<EnergyAction> aria-label={label('action')} value={option?.value} onChange={(action) => changeAction(index, action)}
                        options={options} optionRender={({ data }) => data.available ? data.label : `${data.label} · ${label('draftOnly')}`} />
                    </Form.Item>
                  </Col>
                  <Col xs={12} sm={7} md={5}>
                    <Form.Item label={label('start')}>
                      <Input type="time" aria-label={label('start')} value={period.start ?? ''} onChange={(event) => changePeriod(index, { start: event.target.value })} />
                    </Form.Item>
                  </Col>
                  {(window || !option) && (
                    <Col xs={12} sm={7} md={5}>
                      <Form.Item label={label('end')}>
                        <Input placeholder="06:00" maxLength={5} aria-label={label('end')} value={period.end ?? ''} onChange={(event) => changePeriod(index, { end: event.target.value })} />
                      </Form.Item>
                    </Col>
                  )}
                  {window && (
                    <Col xs={24} sm={10} md={6}>
                      <Form.Item label={label(period.action === 'ac_charge' ? 'targetInput' : 'reserve')}>
                        <InputNumber min={1} max={100} precision={0} style={{ width: '100%' }}
                          value={period.action === 'ac_charge' ? period.target_soc_pct : period.reserve_soc_pct}
                          onChange={(soc) => changePeriod(index, period.action === 'ac_charge'
                            ? { target_soc_pct: soc ?? undefined } : { reserve_soc_pct: soc ?? undefined })} />
                      </Form.Item>
                    </Col>
                  )}
                </Row>
                <Space align="center" wrap>
                  <Switch aria-label={label('once')} checked={period.date !== undefined}
                    checkedChildren={label('once')} unCheckedChildren={label('repeat')}
                    onChange={(once) => changePeriod(index, { date: once ? '' : undefined, days: once ? undefined : energyDays })} />
                  {period.date !== undefined ? (
                    <Input type="date" aria-label={label('date')} value={period.date} onChange={(event) => changePeriod(index, { date: event.target.value })} />
                  ) : (
                    <Checkbox.Group aria-label={label('days')} options={dayOptions} value={period.days ?? []} onChange={(days) => changePeriod(index, { days })} />
                  )}
                  {window && period.start && period.end && period.end < period.start && <Tag>{label('nextDay')}</Tag>}
                  {period.action === 'ac_charge' && period.max_charge_kw !== undefined && (
                    <Tag>{label('chargePowerCap', { power: period.max_charge_kw })}</Tag>
                  )}
                  {option && <Checkbox checked={period.enabled !== false}
                    onChange={(event) => changePeriod(index, { enabled: event.target.checked })}>{label('ruleEnabled')}</Checkbox>}
                </Space>
              </Card>
            )
          })}
          {schedule.can_edit && (
            <Button type="dashed" icon={<PlusOutlined />} onClick={() => addPeriod(firstAction)}>
              {label('addPeriod')}
            </Button>
          )}
          <SettingsEditor settings={schedule.settings} onChange={(settings) => onChange({ ...schedule, settings })} canEdit={schedule.can_edit} />
          {schedule.can_edit && (
            <Space wrap>
              <Button type="primary" disabled={!dirty} loading={busy} onClick={onSave}>{label('save')}</Button>
              {onReload && <Button onClick={onReload}>{label('reload')}</Button>}
            </Space>
          )}
        </Space>
      </Form>
    </Card>
  )
}

function SettingsEditor({ settings, onChange, canEdit }: {
  settings?: EnergyScheduleSettings
  onChange: (settings: EnergyScheduleSettings) => void
  canEdit: boolean
}) {
  const { t, lang } = useTranslation()
  const label = (key: string) => t(`energySchedule.${key}`)
  const tariff = settings?.tariff
  const smartCharge = settings?.smart_charge
  const numericFields = [
    { key: 'reserve_soc_pct', label: 'reserve', min: 1, max: 100, step: 1 },
    { key: 'battery_capacity_kwh', label: 'batteryCapacity', min: 0.01, step: 0.1 },
    { key: 'pv_capacity_kw', label: 'pvCapacity', min: 0.01, step: 0.1 },
  ] as const

  function updateSmartCharge(patch: Partial<EnergySmartChargeSettings>) {
    if (smartCharge) onChange({ ...settings, smart_charge: { ...smartCharge, ...patch } })
  }

  return (
    <Card size="small" title={label('settings')}>
      <Row gutter={12}>
        {numericFields.map((field) => (
          <Col xs={24} md={8} key={field.key}>
            <Form.Item label={label(field.label)}>
              <InputNumber aria-label={label(field.label)} min={field.min} max={'max' in field ? field.max : undefined}
                step={field.step} value={settings?.[field.key]} style={{ width: '100%' }}
                onChange={(value) => onChange({ ...settings, [field.key]: value ?? undefined })} />
            </Form.Item>
          </Col>
        ))}
      </Row>
      <Form.Item label={label('smartCharge')} extra={label('smartChargeDetails')}>
        <Switch aria-label={label('smartCharge')} checked={Boolean(smartCharge)}
          onChange={(enabled) => onChange({ ...settings, smart_charge: enabled ? {
            ready_by: '07:00', grid_start: '22:00', grid_end: '06:00',
            minimum_soc_pct: Number.NaN, max_charge_kw: Number.NaN,
          } : undefined })} />
      </Form.Item>
      {smartCharge && (
        <Row gutter={12}>
          <Col xs={24} sm={12} md={8}>
            <Form.Item label={label('readyBy')}>
              <Input type="time" aria-label={label('readyBy')} value={smartCharge.ready_by}
                onChange={(event) => updateSmartCharge({ ready_by: event.target.value })} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={12} md={8}>
            <Form.Item label={label('gridStart')}>
              <Input type="time" aria-label={label('gridStart')} value={smartCharge.grid_start}
                onChange={(event) => updateSmartCharge({ grid_start: event.target.value })} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={12} md={8}>
            <Form.Item label={label('gridEnd')}>
              <Input aria-label={label('gridEnd')} value={smartCharge.grid_end} placeholder="24:00" maxLength={5}
                onChange={(event) => updateSmartCharge({ grid_end: event.target.value })} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={12} md={8}>
            <Form.Item label={label('minimumSoc')}>
              <InputNumber aria-label={label('minimumSoc')} min={1} max={100} precision={0} style={{ width: '100%' }}
                value={Number.isFinite(smartCharge.minimum_soc_pct) ? smartCharge.minimum_soc_pct : null}
                onChange={(value) => updateSmartCharge({ minimum_soc_pct: value ?? Number.NaN })} />
            </Form.Item>
          </Col>
          <Col xs={24} sm={12} md={8}>
            <Form.Item label={label('maxChargePower')}>
              <InputNumber aria-label={label('maxChargePower')} min={0.01} max={1000} step={0.1} style={{ width: '100%' }}
                value={Number.isFinite(smartCharge.max_charge_kw) ? smartCharge.max_charge_kw : null}
                onChange={(value) => updateSmartCharge({ max_charge_kw: value ?? Number.NaN })} />
            </Form.Item>
          </Col>
          <Col xs={24}>
            <Form.Item label={label('smartChargeAutomatic')} extra={label('smartChargeAutomaticDetails')}>
              <Switch aria-label={label('smartChargeAutomatic')} checked={smartCharge.automatic === true}
                onChange={(automatic) => updateSmartCharge({ automatic })} />
            </Form.Item>
          </Col>
        </Row>
      )}
      {tariff && (
        <>
          <Space align="baseline" wrap>
            <Form.Item label={label('currency')}>
              <Input aria-label={label('currency')} maxLength={3} value={tariff.currency}
                onChange={(event) => onChange({ ...settings, tariff: { ...tariff, confirmed: false, currency: event.target.value.toUpperCase() } })} />
            </Form.Item>
            <Checkbox checked={tariff.confirmed} onChange={(event) => onChange({ ...settings, tariff: { ...tariff, confirmed: event.target.checked } })}>
              {label('tariffConfirmed')}
            </Checkbox>
          </Space>
          {tariff.bands.map((band, index) => {
            const updateBand = (patch: Partial<typeof band>) => onChange({ ...settings, tariff: {
              ...tariff, confirmed: false, bands: tariff.bands.map((item, i) => i === index ? { ...item, ...patch } : item),
            } })
            return (
              <Space key={index} align="baseline" wrap>
                <Form.Item label={label('start')}>
                  <Input aria-label={label('start')} placeholder="00:00" maxLength={5} value={band.start} onChange={(event) => updateBand({ start: event.target.value })} />
                </Form.Item>
                <Form.Item label={label('end')}>
                  <Input aria-label={label('end')} placeholder="24:00" maxLength={5} value={band.end} onChange={(event) => updateBand({ end: event.target.value })} />
                </Form.Item>
                <Form.Item label={label('price')}>
                  <InputNumber aria-label={label('price')} value={band.price} step={0.001} onChange={(price) => updateBand({ price: price ?? Number.NaN })} />
                </Form.Item>
                {canEdit && <Button danger type="text" icon={<DeleteOutlined />} aria-label={t('common.delete')}
                  onClick={() => onChange({ ...settings, tariff: tariff.bands.length > 1 ? {
                    ...tariff, confirmed: false, bands: tariff.bands.filter((_, i) => i !== index),
                  } : undefined })} />}
              </Space>
            )
          })}
        </>
      )}
      {canEdit && (
        <Button type="dashed" icon={<PlusOutlined />} onClick={() => onChange({ ...settings, tariff: {
          currency: tariff?.currency ?? (lang === 'zh' ? 'CNY' : ''), confirmed: false, bands: [
            ...(tariff?.bands ?? []), { start: tariff ? '' : '00:00', end: tariff ? '' : '24:00', price: 0 },
          ],
        } })}>
          {label('addTariff')}
        </Button>
      )}
    </Card>
  )
}
