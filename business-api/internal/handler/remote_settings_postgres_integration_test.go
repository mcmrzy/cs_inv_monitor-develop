//go:build integration

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRemoteConfigSchemaDeviceScopePostgres(t *testing.T) {
	pool := newOverviewTestDB(t)
	_, err := pool.Exec(context.Background(), `
		CREATE TABLE devices (sn text, model text, model_id bigint, user_id bigint, deleted_at timestamptz);
		CREATE TABLE user_device_rel (user_id bigint, device_sn text);
		CREATE TABLE device_models (id bigint, model_code text, lifecycle_status text, is_active bool, specifications jsonb);
		CREATE TABLE device_model_commands (model_id bigint, command_code text, is_enabled bool, confirmation_mode text);
		CREATE TABLE device_model_config_options (model_id bigint, param_key text, min numeric, max numeric, enum_map jsonb, visibility jsonb, validation jsonb);
		CREATE TABLE device_config_schema (param_key text PRIMARY KEY, group_code text, sub_group text, control_type text, scale numeric, unit text,
			min numeric, max numeric, enum_map jsonb, step numeric, permission_code text, confirmation_mode text,
			display_name_key text, sort_order int, visibility jsonb, validation jsonb);
		INSERT INTO devices VALUES ('PANEL-6KU', '6KU', 1, 10, NULL);
		INSERT INTO device_models VALUES (1, '6KU', 'active', true, '{}');
		INSERT INTO devices VALUES
			('PANEL-2KU', 'PWR2KH12H1', 2, 10, NULL),
			('PANEL-3KU', '3KU', NULL, 10, NULL),
			('PANEL-12KU', '12KU', 4, 10, NULL),
			('PANEL-L10', 'CS-L10-6K2', 5, 10, NULL);
		INSERT INTO device_models VALUES
			(2, 'PWR2KH12H1', 'draft', true, '{"other":"preserved"}'),
			(3, '3KU', 'active', true, '{}'),
			(4, '12KU', 'draft', true, '{}'),
			(5, 'CS-L10-6K2', 'active', true, '{}');
		INSERT INTO user_device_rel VALUES (20, 'PANEL-6KU');
		INSERT INTO device_model_commands VALUES (1, 'set_modbus_power_saving', true, NULL);
		INSERT INTO device_config_schema (param_key, group_code, control_type, scale, permission_code, display_name_key, sort_order)
		VALUES ('set_modbus_power_saving', 'general', 'boolean', 1, 'devices:control', 'config.set_modbus_power_saving', 1);
	`)
	require.NoError(t, err)
	migration, err := os.ReadFile("../../../database/migrations/145_6ku_remote_config_catalog.up.sql")
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), string(migration))
	require.NoError(t, err)
	migration, err = os.ReadFile("../../../database/migrations/146_multi_model_remote_config_catalog.up.sql")
	require.NoError(t, err)
	_, err = pool.Exec(context.Background(), string(migration))
	require.NoError(t, err)
	h := DeviceHandler{db: pool, deviceService: service.NewDeviceService(repository.NewDeviceRepository(pool, nil), nil, nil, nil, "", "", pool)}
	for _, actor := range []struct {
		name   string
		userID int64
		admin  bool
		want   int
	}{
		{"owner", 10, false, http.StatusOK},
		{"assigned user", 20, false, http.StatusOK},
		{"other organization", 30, false, http.StatusForbidden},
		{"system administrator", 40, true, http.StatusOK},
	} {
		t.Run(actor.name, func(t *testing.T) {
			router := gin.New()
			router.GET("/devices/by-sn/:sn/config-schema", func(c *gin.Context) {
				c.Set("user_id", actor.userID)
				c.Set("is_system_admin", actor.admin)
				h.GetConfigSchema(c)
			})
			result := httptest.NewRecorder()
			router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, "/devices/by-sn/PANEL-6KU/config-schema", nil))
			// The API envelope carries the application status on HTTP 200.
			require.Equal(t, http.StatusOK, result.Code, result.Body.String())
			if actor.want == http.StatusOK {
				require.Contains(t, result.Body.String(), `"param_key":"set_modbus_power_saving"`)
				require.NotContains(t, result.Body.String(), "set_modbus_bms_address")
				catalog := httptest.NewRecorder()
				router.ServeHTTP(catalog, httptest.NewRequest(http.MethodGet, "/devices/by-sn/PANEL-6KU/config-schema?include_catalog=true", nil))
				require.Equal(t, http.StatusOK, catalog.Code, catalog.Body.String())
				require.Contains(t, catalog.Body.String(), `"param_key":"set_modbus_bms_address"`)
				require.Contains(t, catalog.Body.String(), `"catalog_access":"panel_only"`)
				require.Contains(t, catalog.Body.String(), `"catalog_access":"readback"`)
				require.Contains(t, catalog.Body.String(), `"catalog_access":"parallel_only"`)
				require.Contains(t, catalog.Body.String(), `"catalog_access":"panel_action"`)
			} else {
				require.JSONEq(t, `{"code":403,"message":"permission denied"}`, result.Body.String())
			}
		})
	}

	router := gin.New()
	router.GET("/devices/by-sn/:sn/config-schema", func(c *gin.Context) {
		c.Set("user_id", int64(10))
		h.GetConfigSchema(c)
	})
	for _, model := range []struct {
		sn, code, present, absent string
		count                     int
	}{
		{"PANEL-2KU", "PWR2KH12H1", "set_modbus_low_soc_alarm", "set_modbus_parallel_mode", 51},
		{"PANEL-3KU", "3KU", "set_modbus_3ku_battery_mode", "set_modbus_battery_mode", 45},
		{"PANEL-12KU", "12KU", "set_modbus_parallel_mode", "set_modbus_low_soc_alarm", 52},
		{"PANEL-L10", "CS-L10-6K2", "set_l10_socket_s_soc", "set_modbus_parallel_mode", 84},
	} {
		t.Run(model.code, func(t *testing.T) {
			var count int
			require.NoError(t, pool.QueryRow(context.Background(), `
				SELECT count(*) FROM device_models m
				CROSS JOIN LATERAL jsonb_object_keys(m.specifications->'panel_config_catalog')
				WHERE m.model_code=$1`, model.code).Scan(&count))
			require.Equal(t, model.count, count)
			url := "/devices/by-sn/" + model.sn + "/config-schema"
			result := httptest.NewRecorder()
			router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, url+"?include_catalog=true", nil))
			require.Contains(t, result.Body.String(), `"param_key":"`+model.present+`"`)
			require.NotContains(t, result.Body.String(), model.absent)
			if model.code == "3KU" {
				require.Contains(t, result.Body.String(), `"3":"Gel"`)
			}
			result = httptest.NewRecorder()
			router.ServeHTTP(result, httptest.NewRequest(http.MethodGet, url, nil))
			require.NotContains(t, result.Body.String(), model.present)
		})
	}
}
