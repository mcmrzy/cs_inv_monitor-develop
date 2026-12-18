DROP INDEX IF EXISTS idx_energy_smart_daily_run;
DROP INDEX IF EXISTS idx_energy_smart_due;
DROP INDEX IF EXISTS idx_energy_smart_scan;
ALTER TABLE device_energy_schedules DROP COLUMN IF EXISTS smart_job,
    DROP COLUMN IF EXISTS smart_due_at, DROP COLUMN IF EXISTS smart_next_scan_at;
