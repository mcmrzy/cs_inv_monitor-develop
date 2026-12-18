package repository

import (
	"context"
	"time"
)

type EnergyScheduleRun struct {
	ID               int64     `json:"-"`
	DeviceSN         string    `json:"-"`
	BindingRevision  int64     `json:"-"`
	ScheduleRevision int64     `json:"schedule_revision"`
	PeriodID         string    `json:"period_id"`
	Action           string    `json:"action"`
	ScheduledAt      time.Time `json:"scheduled_at"`
	Status           string    `json:"status"`
	Reason           string    `json:"reason,omitempty"`
	TaskID           *string   `json:"task_id,omitempty"`
}

func (r *EnergyScheduleRepository) DueSchedules(ctx context.Context, now time.Time) ([]EnergySchedule, error) {
	rows, err := r.db.Query(ctx, `SELECT `+energyScheduleColumns+` FROM device_energy_schedules
		WHERE enabled AND next_due_at <= $1 ORDER BY next_due_at LIMIT 32`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var schedules []EnergySchedule
	for rows.Next() {
		s, err := scanEnergySchedule(rows)
		if err != nil {
			return nil, err
		}
		schedules = append(schedules, *s)
	}
	return schedules, rows.Err()
}

// ClaimEnergyRun moves the cursor and claims the occurrence in the same transaction.
// An ambiguous process exit cannot replay a power transition.
func (r *EnergyScheduleRepository) ClaimEnergyRun(ctx context.Context, schedule EnergySchedule, next *time.Time, run *EnergyScheduleRun) (bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE device_energy_schedules SET next_due_at=$4
		WHERE device_sn=$1 AND revision=$2 AND next_due_at=$3 AND enabled`,
		schedule.DeviceSN, schedule.Revision, schedule.NextDueAt, next)
	if err != nil || tag.RowsAffected() != 1 {
		return false, err
	}
	if run == nil {
		return false, tx.Commit(ctx)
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

func (r *EnergyScheduleRepository) EnergyDispatchState(ctx context.Context, run EnergyScheduleRun) (allowed, paused, parallel bool, err error) {
	err = r.db.QueryRow(ctx, `
	SELECT EXISTS(SELECT 1 FROM device_energy_schedules s JOIN binding_state_revisions b ON b.sn=s.device_sn
	              JOIN devices d ON d.sn=s.device_sn AND d.deleted_at IS NULL AND d.user_id IS NOT NULL AND d.user_id>0
	              WHERE s.device_sn=$1 AND s.revision=$2 AND b.revision=$3 AND s.enabled),
	       EXISTS(SELECT 1 FROM device_control_overrides o WHERE o.device_sn=$1 AND o.domain='schedule'
	              AND o.binding_revision=$3 AND o.active AND o.expires_at>NOW() AND o.value->>'paused'='true'),
	       EXISTS(SELECT 1 FROM devices d JOIN device_parallel_state p ON p.station_id=d.station_id
	              WHERE d.sn=$1 AND p.enabled AND p.mode<>'standalone')
	`, run.DeviceSN, run.ScheduleRevision, run.BindingRevision).Scan(&allowed, &paused, &parallel)
	return
}

func (r *EnergyScheduleRepository) RecordEnergyRun(ctx context.Context, run EnergyScheduleRun) error {
	_, err := r.db.Exec(ctx, `UPDATE device_energy_schedule_runs SET status=$5, reason=$6,
	  task_id=COALESCE($7::uuid, task_id), updated_at=NOW()
	  WHERE device_sn=$1 AND binding_revision=$2 AND period_id=$3 AND scheduled_at=$4`,
		run.DeviceSN, run.BindingRevision, run.PeriodID, run.ScheduledAt, run.Status, run.Reason, run.TaskID)
	return err
}

func (r *EnergyScheduleRepository) ListEnergyRuns(ctx context.Context, sn string) ([]EnergyScheduleRun, error) {
	rows, err := r.db.Query(ctx, `
	SELECT r.id,r.schedule_revision,r.period_id,r.action,r.scheduled_at,
	       CASE WHEN c.status='failed' AND c.result_code IS NOT NULL THEN 'failed'
	            WHEN c.status IN ('completed','success','succeeded') AND c.response_data->>'stage' IN ('applied','completed') THEN 'applied'
	            WHEN r.status IN ('sent','pending') AND r.updated_at < NOW()-INTERVAL '2 minutes' THEN 'unknown'
	            ELSE r.status END,
	       CASE WHEN c.status='failed' AND c.result_code IS NOT NULL THEN 'device_rejected'
	            WHEN c.status IN ('completed','success','succeeded') AND c.response_data->>'stage' IN ('applied','completed') THEN ''
	            ELSE r.reason END, r.task_id::text
	FROM device_energy_schedule_runs r JOIN binding_state_revisions b ON b.sn=r.device_sn AND b.revision=r.binding_revision
	LEFT JOIN device_commands c ON c.task_id=r.task_id AND c.device_sn=r.device_sn
	WHERE r.device_sn=$1 ORDER BY r.id DESC LIMIT 50`, sn)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]EnergyScheduleRun, 0)
	for rows.Next() {
		var run EnergyScheduleRun
		if err := rows.Scan(&run.ID, &run.ScheduleRevision, &run.PeriodID, &run.Action, &run.ScheduledAt, &run.Status, &run.Reason, &run.TaskID); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}
