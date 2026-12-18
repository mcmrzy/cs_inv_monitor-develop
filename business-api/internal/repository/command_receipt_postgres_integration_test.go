//go:build integration

package repository

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestCommandReceiptLookup(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL for local PostgreSQL")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE device_cmd_logs(
		id serial, device_sn text, cmd text DEFAULT 'set_buzzer', task_id text, params jsonb,
		status text, result text, message text, data jsonb, sent_at timestamptz DEFAULT now());
		INSERT INTO device_cmd_logs(device_sn,task_id,status,result,message,data) VALUES
		('A','original','pending','delivery unknown',NULL,NULL),
		('A','original','success','OK','verified','{"stage":"applied"}'),
		('B','original','failed','ERR','wrong device',NULL),
		('A',NULL,'success','OK',NULL,'[1,2]');
		INSERT INTO device_cmd_logs(device_sn,task_id,status)
		SELECT 'A', 'newer-'||n, 'sent' FROM generate_series(1,110) AS n`)
	require.NoError(t, err)
	repo := NewDeviceRepository(pool, nil)
	rows, total, err := repo.GetCommandHistory(ctx, "A", 1, 1, "original")
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, rows, 1)
	require.Equal(t, "verified", rows[0]["result_message"])
	require.Equal(t, "applied", rows[0]["data"].(map[string]any)["stage"])
	require.Equal(t, "set_buzzer", rows[0]["command_code"])
	rows, total, err = repo.GetCommandHistory(ctx, "A", 2, 1, "original")
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Len(t, rows, 1)
	require.Equal(t, "delivery unknown", rows[0]["result_message"])
	rows, total, err = repo.GetCommandHistory(ctx, "A", 3, 1, "original")
	require.NoError(t, err)
	require.EqualValues(t, 2, total)
	require.Empty(t, rows)
	rows, total, err = repo.GetCommandHistory(ctx, "A", 1, 1, "absent")
	require.NoError(t, err)
	require.Zero(t, total)
	require.Equal(t, []map[string]any{}, rows)
	rows, total, err = repo.GetCommandHistory(ctx, "A", 1, 120)
	require.NoError(t, err)
	require.EqualValues(t, 113, total)
	require.Len(t, rows, 113)
	require.Equal(t, "", rows[110]["task_id"])
	require.NotContains(t, rows[110], "result_message")
}
