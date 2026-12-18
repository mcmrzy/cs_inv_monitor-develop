package repository

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEnergySchedulePostgresLifecycle(t *testing.T) {
	dsn := os.Getenv("ENERGY_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("ENERGY_TEST_POSTGRES is required for PostgreSQL verification")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "energy_test_" + time.Now().UTC().Format("20060102150405.000000")
	schema = schema[:len(schema)-7] + schema[len(schema)-6:]
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
		CREATE TABLE devices (sn VARCHAR(50) PRIMARY KEY,user_id bigint,deleted_at timestamptz,station_id bigint);
		CREATE TABLE device_parallel_state (station_id bigint,enabled bool,mode text);
		CREATE TABLE binding_state_revisions (sn VARCHAR(64) PRIMARY KEY,revision bigint);
		CREATE TABLE device_commands (task_id uuid PRIMARY KEY,device_sn varchar(50),status text,result_code text,response_data jsonb);
		INSERT INTO devices VALUES ('ENERGY-SN',7,NULL,1);
		INSERT INTO binding_state_revisions VALUES ('ENERGY-SN',1);
	`)
	for _, path := range []string{
		filepath.Join("migrations.archive", "051_energy_schedules_overrides.up.sql"),
		filepath.Join("migrations", "149_energy_schedule_execution.up.sql"),
		filepath.Join("migrations", "150_smart_grid_charge.up.sql"),
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "database", path))
		if err != nil {
			t.Fatal(err)
		}
		exec(string(raw))
	}
	r := NewEnergyScheduleRepository(pool)
	now := time.Now().UTC().Truncate(time.Minute)
	reserve := 35.0
	req := UpsertScheduleReq{Timezone: "UTC", Enabled: true, Periods: []map[string]interface{}{}, UpdatedBy: 7,
		Settings: &EnergyScheduleSettings{ReserveSOCPct: &reserve}, NextDueAt: &now, ArmedActions: []string{"ac_on"}}
	const sn = "ENERGY-SN"
	if _, err := r.UpsertEnergySchedule(ctx, sn, req, 2); !errors.Is(err, ErrRevisionMismatch) {
		t.Fatalf("nonzero initial revision: %v", err)
	}
	s, err := r.UpsertEnergySchedule(ctx, sn, req, 0)
	if err != nil || s.Revision != 1 || s.BindingRevision == nil || *s.BindingRevision != 1 {
		t.Fatalf("save: %#v, %v", s, err)
	}
	req.Settings = nil
	if _, err := r.UpsertEnergySchedule(ctx, sn, req, 0); !errors.Is(err, ErrRevisionMismatch) {
		t.Fatalf("stale plan overwrite: %v", err)
	}
	s, err = r.UpsertEnergySchedule(ctx, sn, req, 1)
	if err != nil || s.Settings == nil || s.Settings.ReserveSOCPct == nil || *s.Settings.ReserveSOCPct != reserve {
		t.Fatalf("edit lost energy settings: %#v, %v", s, err)
	}
	due, err := r.DueSchedules(ctx, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("due: %#v, %v", due, err)
	}
	run := EnergyScheduleRun{DeviceSN: sn, BindingRevision: 1, ScheduleRevision: s.Revision, PeriodID: "t1", Action: "ac_on", ScheduledAt: now, Status: "pending"}
	type result struct {
		claimed bool
		err     error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			claimed, err := r.ClaimEnergyRun(ctx, *s, nil, &run)
			results <- result{claimed, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.claimed == second.claimed {
		t.Fatalf("exactly one worker must claim the occurrence: %+v %+v", first, second)
	}
	allowed, paused, parallel, err := r.EnergyDispatchState(ctx, run)
	if err != nil || !allowed || paused || parallel {
		t.Fatalf("unexpected state: %v %v %v %v", allowed, paused, parallel, err)
	}
	_, err = r.CreateControlOverride(ctx, sn, CreateOverrideReq{Domain: "schedule", Value: map[string]interface{}{"paused": true}, ExpiresAt: now.Add(time.Hour), CreatedBy: 7})
	if err != nil {
		t.Fatal(err)
	}
	_, paused, _, err = r.EnergyDispatchState(ctx, run)
	if err != nil || !paused {
		t.Fatalf("pause: %v, %v", paused, err)
	}

	task := uuid.NewString()
	run.Status, run.TaskID = "sent", &task
	if err := r.RecordEnergyRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO device_commands VALUES($1,$2,'submitted','0','{\"stage\":\"submitted\"}')", task, sn)
	runs, err := r.ListEnergyRuns(ctx, sn)
	if err != nil || len(runs) != 1 || runs[0].Status != "sent" {
		t.Fatalf("submitted: %#v %v", runs, err)
	}
	exec("UPDATE device_commands SET status='success',response_data='{\"stage\":\"completed\"}'")
	runs, err = r.ListEnergyRuns(ctx, sn)
	if err != nil || len(runs) != 1 || runs[0].Status != "applied" {
		t.Fatalf("confirmed: %#v %v", runs, err)
	}

	exec("UPDATE binding_state_revisions SET revision=2")
	allowed, _, _, err = r.EnergyDispatchState(ctx, run)
	if err != nil || allowed {
		t.Fatalf("rebound: %v, %v", allowed, err)
	}
	s, err = r.GetEnergySchedule(ctx, sn)
	if err != nil || s != nil {
		t.Fatalf("exposed previous binding plan: %#v, %v", s, err)
	}
	runs, err = r.ListEnergyRuns(ctx, sn)
	if err != nil || len(runs) != 0 {
		t.Fatalf("exposed previous binding history: %#v, %v", runs, err)
	}
	s, err = r.UpsertEnergySchedule(ctx, sn, req, 0)
	if err != nil || s.BindingRevision == nil || *s.BindingRevision != 2 || (s.Settings != nil && s.Settings.ReserveSOCPct != nil) {
		t.Fatalf("new binding: %#v, %v", s, err)
	}

	req.Settings = &EnergyScheduleSettings{SmartCharge: &EnergySmartCharge{Automatic: true}}
	req.ArmedActions = []string{"ac_on"}
	s, err = r.UpsertEnergySchedule(ctx, sn, req, s.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if plans, err := r.ClaimSmartChargeScans(ctx, time.Now().Add(time.Minute)); err != nil || len(plans) != 0 {
		t.Fatalf("unarmed controller started smart scheduling: %+v %v", plans, err)
	}
	req.ArmedActions = []string{"ac_charge"}
	s, err = r.UpsertEnergySchedule(ctx, sn, req, s.Revision)
	if err != nil {
		t.Fatal(err)
	}
	plans, err := r.ClaimSmartChargeScans(ctx, time.Now().Add(time.Minute))
	if err != nil || len(plans) != 1 || plans[0].Revision != s.Revision {
		t.Fatalf("smart scan: %+v %v", plans, err)
	}
	job := SmartChargeJob{StartsAt: now.Add(time.Minute), EndsAt: now.Add(time.Hour), ReadyAt: now.Add(time.Hour),
		GeneratedAt: now, TargetSOC: 65, MaxChargeKW: 1.5}
	if err := r.SaveSmartChargeJob(ctx, *s, &job); err != nil {
		t.Fatal(err)
	}
	jobs, err := r.DueSmartChargeJobs(ctx, now.Add(2*time.Minute))
	if err != nil || len(jobs) != 1 || jobs[0].MaxChargeKW != 1.5 {
		t.Fatalf("smart job: %+v %v", jobs, err)
	}
	smartRun := EnergyScheduleRun{DeviceSN: sn, BindingRevision: 2, ScheduleRevision: s.Revision,
		PeriodID: "smart:2026-12-11", Action: "ac_charge", ScheduledAt: job.StartsAt, Status: "pending"}
	claimed, err := r.ClaimSmartChargeJob(ctx, jobs[0], smartRun)
	if err != nil || !claimed {
		t.Fatalf("claim smart job: %v %v", claimed, err)
	}
	job.StartsAt = job.StartsAt.Add(time.Minute)
	if err := r.SaveSmartChargeJob(ctx, *s, &job); err != nil {
		t.Fatal(err)
	}
	jobs, err = r.DueSmartChargeJobs(ctx, now.Add(3*time.Minute))
	if err != nil || len(jobs) != 1 {
		t.Fatalf("second smart job: %+v %v", jobs, err)
	}
	smartRun.ScheduledAt = job.StartsAt
	claimed, err = r.ClaimSmartChargeJob(ctx, jobs[0], smartRun)
	if err != nil || claimed {
		t.Fatalf("duplicate automatic charge deadline: %v %v", claimed, err)
	}
}
