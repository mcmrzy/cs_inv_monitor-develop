ALTER TABLE device_energy_schedules
    ADD COLUMN IF NOT EXISTS smart_next_scan_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS smart_due_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS smart_job JSONB;

CREATE INDEX IF NOT EXISTS idx_energy_smart_scan ON device_energy_schedules (smart_next_scan_at)
    WHERE enabled AND smart_next_scan_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_energy_smart_due ON device_energy_schedules (smart_due_at)
    WHERE enabled AND smart_due_at IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_energy_smart_daily_run
    ON device_energy_schedule_runs (device_sn, binding_revision, period_id)
    WHERE left(period_id, 6) = 'smart:';
