DROP TABLE IF EXISTS device_energy_schedule_runs;
DROP INDEX IF EXISTS idx_energy_schedule_due;
ALTER TABLE device_control_overrides DROP COLUMN IF EXISTS binding_revision;
ALTER TABLE device_energy_schedules
    DROP COLUMN IF EXISTS armed_actions,
    DROP COLUMN IF EXISTS binding_revision,
    DROP COLUMN IF EXISTS next_due_at,
    DROP COLUMN IF EXISTS settings;
