//go:build integration

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"inv-device-server/internal/repository"
)

func TestReportedConfigV2RevisionDomain(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to a dedicated PostgreSQL test database")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close(ctx)
	schema := fmt.Sprintf("modbus_config_%d", time.Now().UnixNano())
	ident := pgx.Identifier{schema}.Sanitize()
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+ident)
	require.NoError(t, err)
	defer admin.Exec(ctx, "DROP SCHEMA "+ident+" CASCADE")

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()

	_, err = pool.Exec(ctx, `
		CREATE TABLE device_models (
			id INTEGER PRIMARY KEY, model_code TEXT, specifications JSONB,
			is_active BOOLEAN NOT NULL DEFAULT TRUE, lifecycle_status TEXT NOT NULL DEFAULT 'active'
		);
		INSERT INTO device_models VALUES
			(3, '6KU', '{}'), (6, '12KU', '{"uart_protocol":"modbus_rtu_v1.27"}');
		CREATE TABLE devices (sn TEXT PRIMARY KEY, model_id INTEGER, deleted_at TIMESTAMPTZ);
		CREATE TABLE device_model_config_options (
			model_id INTEGER, param_key TEXT, min NUMERIC, max NUMERIC, enum_map JSONB,
			visibility JSONB, validation JSONB
		);
		CREATE TABLE device_config_schema (
			param_key TEXT PRIMARY KEY, group_code TEXT, sub_group TEXT, control_type TEXT, scale NUMERIC,
			unit TEXT, min NUMERIC, max NUMERIC, enum_map JSONB, step NUMERIC, permission_code TEXT,
			confirmation_mode TEXT, display_name_key TEXT, sort_order INTEGER, visibility JSONB, validation JSONB
		);
		INSERT INTO device_config_schema (param_key, group_code, control_type, scale, min, max,
		                                  permission_code, display_name_key, sort_order)
		VALUES ('set_overload_restart', 'general', 'boolean', 1, 0, 1, 'devices:control', 'overload_restart', 1);
		INSERT INTO device_config_schema (param_key, group_code, control_type, scale, min, max,
		                                  permission_code, display_name_key, sort_order, validation)
		VALUES ('set_soc_back_utl', 'soc', 'number', 1, 0, 100, 'devices:control', 'soc_back_utl', 2, '{"lte":"set_soc_back_bat"}'),
		       ('set_soc_back_bat', 'soc', 'number', 1, 0, 100, 'devices:control', 'soc_back_bat', 3, '{}');
		INSERT INTO device_model_config_options (model_id, param_key, enum_map, validation)
		VALUES (3, 'set_soc_back_utl', '{"50":"50%"}', '{}');
		CREATE TABLE device_control_state (
			device_sn TEXT PRIMARY KEY, protocol_version INTEGER, desired JSONB NOT NULL DEFAULT '{}',
			reported JSONB, reported_revision BIGINT, sync_status TEXT, reported_at TIMESTAMPTZ, updated_at TIMESTAMPTZ
		);
		CREATE TABLE device_config_changes (
			device_sn TEXT, param_key TEXT, old_value JSONB, new_value JSONB, source TEXT, rev BIGINT
		);`)
	require.NoError(t, err)

	cache := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: cache.Addr()})
	defer rdb.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer registry.Close()
	parser := &ProtocolParser{
		repo: repository.NewDeviceRepository(pool), rdb: rdb,
		apiServer: registry.URL, httpClient: registry.Client(),
	}
	const oldRevision = 1789971959
	oldTime := time.Unix(oldRevision, 0).UTC()
	newTime := time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name          string
		info          string
		modelID       int
		stale         bool
		accepted      bool
		retainUtility bool
	}{
		{name: "explicit Modbus info without model", info: `{"dsp_protocol":"modbus_rtu_v1.27"}`, accepted: true},
		{name: "Modbus capability suffix", info: `{"model":"6KU","dsp_protocol":"modbus_rtu_v1.27","modbus_ac_power":true}`, accepted: true, retainUtility: true},
		{name: "Modbus without info model uses the active 6KU binding", info: `{"dsp_protocol":"modbus_rtu_v1.27"}`, modelID: 3, accepted: true, retainUtility: true},
		{name: "active assigned Modbus model without info", modelID: 6, accepted: true},
		{name: "explicit direct controller overrides binding", info: `{"dsp_protocol":"direct_uart_03_04_25"}`, modelID: 6},
		{name: "model without a configured protocol keeps legacy revision rules", modelID: 3},
		{name: "unknown controller keeps legacy revision rules"},
		{name: "Modbus rejects an older timestamp", info: `{"dsp_protocol":"modbus_rtu_v1.27"}`, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sn := t.Name()
			_, err := pool.Exec(ctx, `
				INSERT INTO device_control_state(device_sn,reported,reported_revision,reported_at)
				VALUES($1, '{"set_overload_restart":0}', $2, $3)`, sn, int64(oldRevision), oldTime)
			require.NoError(t, err)
			if tc.modelID != 0 {
				_, err := pool.Exec(ctx, "INSERT INTO devices(sn, model_id) VALUES ($1, $2)", sn, tc.modelID)
				require.NoError(t, err)
			}
			if tc.info != "" {
				require.NoError(t, parser.handleInfo(ctx, &RawMessage{SN: sn, Payload: []byte(tc.info)}))
			}

			eventTime, revision := newTime, int64(8)
			if tc.stale {
				eventTime, revision = oldTime.Add(-time.Second), oldRevision+1
			}
			payload := fmt.Sprintf(
				`{"t":%d,"v":2,"data":{"rev":%d,"params":{"set_overload_restart":1,"set_soc_back_utl":50,"set_soc_back_bat":40}}}`,
				eventTime.Unix(), revision,
			)
			require.NoError(t, parser.handleReportedConfig(ctx, &RawMessage{SN: sn, Payload: []byte(payload)}))

			var storedRevision int64
			var storedTime time.Time
			var storedValue int
			var storedUtility *int
			err = pool.QueryRow(ctx, `
				SELECT reported_revision, reported_at, (reported->>'set_overload_restart')::int,
				       (reported->>'set_soc_back_utl')::int
				FROM device_control_state WHERE device_sn=$1`, sn).Scan(&storedRevision, &storedTime, &storedValue, &storedUtility)
			require.NoError(t, err)
			if tc.retainUtility {
				require.NotNil(t, storedUtility)
				require.Equal(t, 50, *storedUtility)
			} else {
				require.Nil(t, storedUtility)
			}
			if tc.accepted {
				require.Equal(t, revision, storedRevision)
				require.True(t, storedTime.Equal(eventTime))
				require.Equal(t, 1, storedValue)
			} else {
				require.Equal(t, int64(oldRevision), storedRevision)
				require.True(t, storedTime.Equal(oldTime))
				require.Equal(t, 0, storedValue)
			}
		})
	}
}
