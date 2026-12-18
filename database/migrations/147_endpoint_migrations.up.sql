CREATE TABLE IF NOT EXISTS endpoint_migrations (
    revision integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    scope text NOT NULL CHECK (scope IN ('app', 'panel')),
    api_base_url text NOT NULL DEFAULT '',
    mqtt_host text NOT NULL DEFAULT '',
    mqtt_port integer NOT NULL DEFAULT 0,
    app_percent integer NOT NULL DEFAULT 0,
    created_by bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    paused_by bigint,
    paused_at timestamptz,
    CHECK (
        (scope = 'app' AND api_base_url <> '' AND mqtt_host = '' AND mqtt_port = 0 AND app_percent BETWEEN 1 AND 100) OR
        (scope = 'panel' AND api_base_url = '' AND mqtt_host <> '' AND mqtt_port BETWEEN 1 AND 65535 AND app_percent = 0)
    )
);

CREATE TABLE IF NOT EXISTS endpoint_migration_targets (
    revision integer NOT NULL REFERENCES endpoint_migrations(revision),
    sn varchar(16) NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (
        status IN ('pending', 'received', 'applied', 'rolled_back', 'failed')
    ),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (revision, sn)
);

CREATE INDEX IF NOT EXISTS endpoint_migration_targets_sn_idx
    ON endpoint_migration_targets (sn, revision DESC);
