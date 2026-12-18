package repository

import (
	"context"
	"encoding/json"
	"time"
)

type SmartChargeJob struct {
	DeviceSN        string    `json:"-"`
	Revision        int64     `json:"-"`
	BindingRevision int64     `json:"-"`
	StartsAt        time.Time `json:"-"`
	ReadyAt         time.Time `json:"ready_at"`
	EndsAt          time.Time `json:"ends_at"`
	GeneratedAt     time.Time `json:"generated_at"`
	TargetSOC       int       `json:"target_soc_pct"`
	MaxChargeKW     float64   `json:"max_charge_kw"`
}

func (r *EnergyScheduleRepository) ClaimSmartChargeScans(ctx context.Context, now time.Time) ([]EnergySchedule, error) {
	rows, err := r.db.Query(ctx, `WITH due AS (
		SELECT device_sn FROM device_energy_schedules WHERE enabled AND smart_next_scan_at <= $1
		ORDER BY smart_next_scan_at LIMIT 4 FOR UPDATE SKIP LOCKED
	)
	UPDATE device_energy_schedules SET smart_next_scan_at=$1+INTERVAL '10 minutes'
	WHERE device_sn IN (SELECT device_sn FROM due)
	RETURNING `+energyScheduleColumns, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var plans []EnergySchedule
	for rows.Next() {
		plan, err := scanEnergySchedule(rows)
		if err != nil {
			return nil, err
		}
		plans = append(plans, *plan)
	}
	return plans, rows.Err()
}

func (r *EnergyScheduleRepository) SaveSmartChargeJob(ctx context.Context, schedule EnergySchedule, job *SmartChargeJob) error {
	var due *time.Time
	var payload []byte
	if job != nil {
		due = &job.StartsAt
		var err error
		payload, err = json.Marshal(job)
		if err != nil {
			return err
		}
	}
	_, err := r.db.Exec(ctx, `UPDATE device_energy_schedules SET smart_job=$3,smart_due_at=$4
		WHERE device_sn=$1 AND revision=$2 AND smart_next_scan_at IS NOT NULL
		AND binding_revision=(SELECT revision FROM binding_state_revisions WHERE sn=$1)
		AND (smart_due_at IS NULL OR smart_due_at>NOW()+INTERVAL '2 minutes')`,
		schedule.DeviceSN, schedule.Revision, payload, due)
	return err
}

func (r *EnergyScheduleRepository) DueSmartChargeJobs(ctx context.Context, now time.Time) ([]SmartChargeJob, error) {
	rows, err := r.db.Query(ctx, `SELECT device_sn,revision,binding_revision,smart_due_at,smart_job
		FROM device_energy_schedules WHERE enabled AND smart_due_at <= $1
		ORDER BY smart_due_at LIMIT 32`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []SmartChargeJob
	for rows.Next() {
		var job SmartChargeJob
		var raw []byte
		if err := rows.Scan(&job.DeviceSN, &job.Revision, &job.BindingRevision, &job.StartsAt, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &job); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (r *EnergyScheduleRepository) ClaimSmartChargeJob(ctx context.Context, job SmartChargeJob, run EnergyScheduleRun) (bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE device_energy_schedules SET smart_job=NULL,smart_due_at=NULL
		WHERE device_sn=$1 AND revision=$2 AND binding_revision=$3 AND smart_due_at=$4 AND enabled`,
		job.DeviceSN, job.Revision, job.BindingRevision, job.StartsAt)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	tag, err = tx.Exec(ctx, `INSERT INTO device_energy_schedule_runs
		(device_sn,binding_revision,schedule_revision,period_id,action,scheduled_at,status,reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`,
		run.DeviceSN, run.BindingRevision, run.ScheduleRevision, run.PeriodID, run.Action, run.ScheduledAt, run.Status, run.Reason)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, tx.Commit(ctx)
}
