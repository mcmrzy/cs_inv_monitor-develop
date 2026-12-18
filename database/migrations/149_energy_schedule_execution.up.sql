ALTER TABLE device_energy_schedules
    ADD COLUMN IF NOT EXISTS settings JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS next_due_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS binding_revision BIGINT,
    ADD COLUMN IF NOT EXISTS armed_actions TEXT[] NOT NULL DEFAULT '{}';

ALTER TABLE device_control_overrides ADD COLUMN IF NOT EXISTS binding_revision BIGINT;

CREATE INDEX IF NOT EXISTS idx_energy_schedule_due ON device_energy_schedules (next_due_at)
    WHERE enabled AND next_due_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS device_energy_schedule_runs (
    id BIGSERIAL PRIMARY KEY,
    device_sn VARCHAR(50) NOT NULL,
    binding_revision BIGINT NOT NULL,
    schedule_revision BIGINT NOT NULL,
    period_id VARCHAR(64) NOT NULL,
    action VARCHAR(24) NOT NULL,
    scheduled_at TIMESTAMPTZ NOT NULL,
    status VARCHAR(16) NOT NULL CHECK (status IN ('pending','sent','applied','skipped','failed','unknown')),
    reason VARCHAR(48) NOT NULL DEFAULT '',
    task_id UUID,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (device_sn, binding_revision, period_id, scheduled_at)
);
CREATE INDEX IF NOT EXISTS idx_energy_schedule_runs_device ON device_energy_schedule_runs (device_sn, id DESC);
