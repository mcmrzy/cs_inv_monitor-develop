//go:build integration

package repository

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestDeviceIssueAndCommandQueries(t *testing.T) {
	pool := setupOTAHardwareDB(t, false)
	ctx := context.Background()
	hardwareExec(t, pool, `
 ALTER TABLE devices ADD COLUMN created_at timestamptz DEFAULT now(),ADD COLUMN last_online_at timestamptz,ADD COLUMN reported_model text;
 CREATE TABLE device_models(id int,model_code text);
 CREATE TABLE v_device_latest(device_sn text,updated_at timestamptz);
 CREATE TABLE notifications(device_sn text,notify_type text,created_at timestamptz);
 INSERT INTO devices(sn,model,firmware_esp) VALUES('SN-A','3KU','0.6.9-modbus-full'),('SN-B','3KU','0.6.12-modbus-full');
 INSERT INTO firmware_versions(model,version,target_chip,file_url,status,release_status) VALUES('3KU','0.6.10-modbus-full','esp','test',1,'published');
 INSERT INTO device_upgrades(device_sn,status) VALUES('SN-A','failed');
 INSERT INTO notifications SELECT 'SN-A','device_offline',now()-i*interval '10 minutes' FROM generate_series(1,3) i;
 CREATE TABLE device_cmd_logs(id serial,device_sn text,task_id text,cmd text,params jsonb,status text,result text,message text,data jsonb,sent_at timestamptz DEFAULT now());
 INSERT INTO device_cmd_logs(device_sn,task_id,cmd,status) SELECT 'SN-A',i::text,'query','sent' FROM generate_series(1,102) i;
 INSERT INTO device_cmd_logs(device_sn,task_id,cmd,status) VALUES('SN-B','1','query','failed');
 `)
	for k, want := range map[string]int{"firmware": 1, "long_offline": 0, "no_data": 2, "model": 2, "ota_failed": 1, "flapping": 1} {
		var got int
		require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM devices d LEFT JOIN device_models dm ON dm.model_code=d.model WHERE true"+DeviceIssueClause(k)).Scan(&got))
		require.Equal(t, want, got, k)
	}
	records, total, err := NewDeviceRepository(pool, nil).GetCommandHistory(ctx, "SN-A", 1, 20, "1")
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, records, 1)
	require.Equal(t, "sent", records[0]["status"])
}
