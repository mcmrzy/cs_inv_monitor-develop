package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrRevisionMismatch 乐观锁版本不匹配
var ErrRevisionMismatch = errors.New("revision mismatch: schedule was modified by another request")

// EnergySchedule 设备能源计划
type EnergySchedule struct {
	DeviceSN        string                   `json:"device_sn"`
	Timezone        string                   `json:"timezone"`
	Revision        int64                    `json:"revision"`
	Enabled         bool                     `json:"enabled"`
	Periods         []map[string]interface{} `json:"periods"`
	UpdatedBy       *int64                   `json:"updated_by"`
	UpdatedAt       time.Time                `json:"updated_at"`
	Settings        *EnergyScheduleSettings  `json:"settings,omitempty"`
	NextDueAt       *time.Time               `json:"next_due_at,omitempty"`
	BindingRevision *int64                   `json:"-"`
	ArmedActions    []string                 `json:"-"`
}

// UpsertScheduleReq 更新能源计划请求
type UpsertScheduleReq struct {
	Timezone     string                   `json:"timezone"`
	Enabled      bool                     `json:"enabled"`
	Periods      []map[string]interface{} `json:"periods"`
	UpdatedBy    int64                    `json:"updated_by"`
	Settings     *EnergyScheduleSettings  `json:"settings,omitempty"`
	NextDueAt    *time.Time               `json:"-"`
	ArmedActions []string                 `json:"-"`
}

type EnergyScheduleSettings struct {
	Tariff             *EnergyTariff      `json:"tariff,omitempty"`
	ReserveSOCPct      *float64           `json:"reserve_soc_pct,omitempty"`
	BatteryCapacityKWh *float64           `json:"battery_capacity_kwh,omitempty"`
	PVCapacityKW       *float64           `json:"pv_capacity_kw,omitempty"`
	SmartCharge        *EnergySmartCharge `json:"smart_charge,omitempty"`
}

type EnergySmartCharge struct {
	ReadyBy       string  `json:"ready_by"`
	GridStart     string  `json:"grid_start"`
	GridEnd       string  `json:"grid_end"`
	MinimumSOCPct int     `json:"minimum_soc_pct"`
	MaxChargeKW   float64 `json:"max_charge_kw"`
	Automatic     bool    `json:"automatic,omitempty"`
}

type EnergyTariff struct {
	Currency  string             `json:"currency"`
	Bands     []EnergyTariffBand `json:"bands"`
	Confirmed bool               `json:"confirmed"`
}

type EnergyTariffBand struct {
	Start string  `json:"start"`
	End   string  `json:"end"`
	Price float64 `json:"price"`
}

// ControlOverride 临时控制覆盖
type ControlOverride struct {
	ID        int64                  `json:"id"`
	DeviceSN  string                 `json:"device_sn"`
	Domain    string                 `json:"domain"`
	Value     map[string]interface{} `json:"value"`
	ExpiresAt time.Time              `json:"expires_at"`
	TaskID    *string                `json:"task_id"`
	CreatedBy int64                  `json:"created_by"`
	CreatedAt time.Time              `json:"created_at"`
	Active    bool                   `json:"active"`
}

// CreateOverrideReq 创建临时覆盖请求
type CreateOverrideReq struct {
	Domain    string                 `json:"domain"`
	Value     map[string]interface{} `json:"value"`
	ExpiresAt time.Time              `json:"expires_at"`
	TaskID    *string                `json:"task_id"`
	CreatedBy int64                  `json:"created_by"`
}

type EnergyScheduleRepository struct {
	db *pgxpool.Pool
}

func NewEnergyScheduleRepository(db *pgxpool.Pool) *EnergyScheduleRepository {
	return &EnergyScheduleRepository{db: db}
}

const energyScheduleColumns = `device_sn, timezone, revision, enabled, periods, updated_by, updated_at,
	settings, next_due_at, binding_revision, armed_actions`

func scanEnergySchedule(row pgx.Row) (*EnergySchedule, error) {
	var s EnergySchedule
	var periodsRaw, settingsRaw []byte
	err := row.Scan(&s.DeviceSN, &s.Timezone, &s.Revision, &s.Enabled, &periodsRaw, &s.UpdatedBy, &s.UpdatedAt,
		&settingsRaw, &s.NextDueAt, &s.BindingRevision, &s.ArmedActions)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(periodsRaw, &s.Periods); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(settingsRaw, &s.Settings); err != nil {
		return nil, err
	}
	if s.Periods == nil {
		s.Periods = []map[string]interface{}{}
	}
	return &s, nil
}

func (r *EnergyScheduleRepository) GetEnergySchedule(ctx context.Context, sn string) (*EnergySchedule, error) {
	s, err := scanEnergySchedule(r.db.QueryRow(ctx, `
		SELECT `+energyScheduleColumns+` FROM device_energy_schedules WHERE device_sn = $1
		AND (binding_revision IS NULL OR binding_revision=(SELECT revision FROM binding_state_revisions WHERE sn=$1))`, sn))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return s, nil
}

func (r *EnergyScheduleRepository) UpsertEnergySchedule(ctx context.Context, sn string, req UpsertScheduleReq, expectedRevision int64) (*EnergySchedule, error) {
	periodsRaw, err := json.Marshal(req.Periods)
	if err != nil {
		return nil, err
	}
	var settingsRaw []byte
	if req.Settings != nil {
		settingsRaw, err = json.Marshal(req.Settings)
		if err != nil {
			return nil, err
		}
	}
	if req.ArmedActions == nil {
		req.ArmedActions = []string{}
	}
	s, err := scanEnergySchedule(r.db.QueryRow(ctx, `
		INSERT INTO device_energy_schedules (device_sn, timezone, revision, enabled, periods, updated_by, updated_at, settings, next_due_at, binding_revision, armed_actions, smart_next_scan_at)
		SELECT $1::varchar, $2::varchar, 1, $3::bool, $4::jsonb, $5::bigint, NOW(), coalesce($7::jsonb, '{}'::jsonb), $8::timestamptz, b.revision, $9::text[],
			CASE WHEN $3 AND 'ac_charge'=ANY($9) AND $7#>>'{smart_charge,automatic}'='true' THEN NOW() END
		FROM binding_state_revisions b JOIN devices d ON d.sn=b.sn AND d.deleted_at IS NULL
		WHERE b.sn=$1 AND ($6::bigint=0 OR EXISTS(SELECT 1 FROM device_energy_schedules WHERE device_sn=$1))
		ON CONFLICT (device_sn) DO UPDATE SET
			timezone = EXCLUDED.timezone,
			enabled = EXCLUDED.enabled,
			periods = EXCLUDED.periods,
			updated_by = EXCLUDED.updated_by,
			updated_at = NOW(),
			settings = CASE WHEN device_energy_schedules.binding_revision IS NULL OR
			 device_energy_schedules.binding_revision=EXCLUDED.binding_revision
			 THEN COALESCE($7::jsonb, device_energy_schedules.settings) ELSE EXCLUDED.settings END,
			next_due_at = EXCLUDED.next_due_at,
			binding_revision = EXCLUDED.binding_revision,
			armed_actions = EXCLUDED.armed_actions,
			smart_job = NULL, smart_due_at = NULL,
			smart_next_scan_at = CASE WHEN EXCLUDED.enabled AND 'ac_charge'=ANY(EXCLUDED.armed_actions)
			 AND (CASE WHEN $7 IS NULL AND (device_energy_schedules.binding_revision IS NULL OR
			 device_energy_schedules.binding_revision=EXCLUDED.binding_revision)
			 THEN device_energy_schedules.settings ELSE EXCLUDED.settings END)#>>'{smart_charge,automatic}'='true'
			 THEN NOW() END,
			revision = device_energy_schedules.revision + 1
		WHERE ((device_energy_schedules.binding_revision IS NULL OR device_energy_schedules.binding_revision=EXCLUDED.binding_revision)
		       AND device_energy_schedules.revision=$6)
		   OR (device_energy_schedules.binding_revision<>EXCLUDED.binding_revision AND $6=0)
		RETURNING `+energyScheduleColumns, sn, req.Timezone, req.Enabled, periodsRaw, req.UpdatedBy, expectedRevision,
		settingsRaw, req.NextDueAt, req.ArmedActions))

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// RETURNING 返回空行说明 WHERE 条件不满足（revision 不匹配）
			return nil, ErrRevisionMismatch
		}
		return nil, err
	}
	return s, nil
}

func (r *EnergyScheduleRepository) CreateControlOverride(ctx context.Context, sn string, req CreateOverrideReq) (*ControlOverride, error) {
	valueRaw, _ := json.Marshal(req.Value)
	var o ControlOverride
	var valueResult []byte
	err := r.db.QueryRow(ctx, `
		INSERT INTO device_control_overrides (device_sn, domain, value, expires_at, task_id, created_by, binding_revision)
		SELECT $1::varchar, $2::varchar, $3::jsonb, $4::timestamptz, $5::uuid, $6::bigint, b.revision
		FROM binding_state_revisions b WHERE b.sn=$1
		RETURNING id, device_sn, domain, value, expires_at, task_id, created_by, created_at, active`,
		sn, req.Domain, valueRaw, req.ExpiresAt, req.TaskID, req.CreatedBy,
	).Scan(
		&o.ID, &o.DeviceSN, &o.Domain, &valueResult, &o.ExpiresAt, &o.TaskID, &o.CreatedBy, &o.CreatedAt, &o.Active)
	if err != nil {
		return nil, err
	}
	if valueResult != nil {
		json.Unmarshal(valueResult, &o.Value)
	}
	return &o, nil
}

func (r *EnergyScheduleRepository) ListActiveOverrides(ctx context.Context, sn string) ([]ControlOverride, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, device_sn, domain, value, expires_at, task_id, created_by, created_at, active
		FROM device_control_overrides
		WHERE device_sn = $1 AND active = TRUE AND expires_at > NOW()
		AND (binding_revision IS NULL OR binding_revision=(SELECT revision FROM binding_state_revisions WHERE sn=$1))
		ORDER BY created_at DESC`, sn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// 初始化为空切片：JSON 序列化为 [] 而非 null，避免前端数组契约校验失败
	overrides := make([]ControlOverride, 0)
	for rows.Next() {
		var o ControlOverride
		var valueRaw []byte
		if err := rows.Scan(
			&o.ID, &o.DeviceSN, &o.Domain, &valueRaw, &o.ExpiresAt, &o.TaskID,
			&o.CreatedBy, &o.CreatedAt, &o.Active); err != nil {
			return nil, err
		}
		if valueRaw != nil {
			json.Unmarshal(valueRaw, &o.Value)
		}
		overrides = append(overrides, o)
	}
	return overrides, rows.Err()
}

func (r *EnergyScheduleRepository) CancelOverride(ctx context.Context, sn string, id int64) error {
	tag, err := r.db.Exec(ctx, `
		UPDATE device_control_overrides SET active = FALSE
		WHERE device_sn = $1 AND id = $2 AND active = TRUE
		AND (binding_revision IS NULL OR binding_revision=(SELECT revision FROM binding_state_revisions WHERE sn=$1))`, sn, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
