//go:build integration

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"inv-api-server/internal/repository"
)

// Exercise the real audit transactions independently of hypertable installation.
// The full schema tests separately cover preparation, device lookup and notices.
func TestControlDeliveryPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL for local PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE device_cmd_logs(device_sn text, task_id text primary key, cmd text, params jsonb, status text, sent_at timestamptz, result text);
 CREATE TEMP TABLE device_commands(task_id uuid primary key,device_sn text,command_code text,requested_args jsonb,status text,timeout_at timestamptz,result_message text,queued_at timestamptz,sent_at timestamptz,completed_at timestamptz);
 CREATE TEMP TABLE device_control_state(device_sn text primary key,desired jsonb,desired_version bigint,sync_status text,desired_at timestamptz,last_task_id uuid,updated_at timestamptz);
 CREATE TEMP TABLE device_control_events(device_sn text,task_id uuid,event_type text,new_value jsonb);
 SET search_path=pg_temp;`)
	require.NoError(t, err)
	for i, tc := range []struct {
		name   string
		code   int
		status string
	}{
		{"sent", 200, "sent"}, {"offline", 503, "queued"}, {"rejected", 500, "failed"}, {"unavailable", 503, "failed"}, {"uncertain", 503, "pending"}, {"lost", 0, "pending"},
		{"restart", 503, "failed"}, {"self_test", 503, "failed"}, {"fault_reset", 503, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.code == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(tc.code)
			}))
			defer server.Close()
			mr := miniredis.RunT(t)
			sn := "SN-" + tc.name
			key := "device:cmd:queue:" + sn
			var cache *redis.Client
			if tc.name != "unavailable" {
				cache = redis.NewClient(&redis.Options{Addr: mr.Addr()})
				defer cache.Close()
			}
			if tc.name == "uncertain" {
				require.NoError(t, mr.Set(key, "wrong type"))
			}
			svc := NewDeviceService(repository.NewDeviceRepository(pool, nil), cache, nil, nil, server.URL, "", pool)
			cmd := &PreparedCommand{Command: "set_buzzer", TaskID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Params: map[string]any{"value": 1}, HasV2Spec: true, Args: []any{1}}
			if tc.name == "restart" || tc.name == "self_test" || tc.name == "fault_reset" {
				cmd.Command, cmd.Params, cmd.Args = tc.name, map[string]any{}, []any{}
			}
			id, sendErr := svc.SendPreparedCommand(ctx, sn, cmd)
			if tc.status == "failed" {
				require.Error(t, sendErr)
				require.Empty(t, id)
				require.False(t, mr.Exists(key))
			} else {
				require.Equal(t, cmd.TaskID, id)
				if tc.status == "pending" {
					require.ErrorContains(t, sendErr, ErrDeliveryUnknown)
				} else {
					require.NoError(t, sendErr)
				}
			}
			require.Equal(t, tc.status == "queued", cmd.Queued)
			if cmd.Queued {
				require.EqualValues(t, 1, cache.LLen(ctx, key).Val())
			}
			var legacy, status, message string
			var queued, sent, completed, desired, event bool
			err := pool.QueryRow(ctx, `SELECT l.status,c.status,c.result_message,c.queued_at IS NOT NULL,c.sent_at IS NOT NULL,c.completed_at IS NOT NULL,
     EXISTS(SELECT 1 FROM device_control_state WHERE last_task_id=c.task_id AND desired->>'set_buzzer'='1'),
     EXISTS(SELECT 1 FROM device_control_events WHERE task_id=c.task_id)
     FROM device_commands c JOIN device_cmd_logs l ON c.task_id::text=l.task_id AND l.device_sn=c.device_sn WHERE c.task_id=$1::uuid`, cmd.TaskID).Scan(&legacy, &status, &message, &queued, &sent, &completed, &desired, &event)
			require.NoError(t, err)
			require.Equal(t, tc.status, legacy)
			require.Equal(t, tc.status, status)
			require.Equal(t, tc.status == "queued", queued)
			require.Equal(t, tc.status == "sent", sent)
			require.Equal(t, tc.status == "failed", completed)
			require.Equal(t, tc.status == "sent", desired)
			require.Equal(t, desired, event)
			if tc.status == "pending" {
				require.Contains(t, message, "未知")
			}
		})
	}
}
