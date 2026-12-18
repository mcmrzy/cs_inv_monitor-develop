package service

import (
	"context"
	"encoding/json"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestControlSampleIsolation(t *testing.T) {
	srv := miniredis.RunT(t)
	db := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	defer db.Close()
	p := NewPreconditionChecker(db)
	ctx := context.Background()
	now := time.Now().UTC()
	group := func(stamp time.Time, data map[string]any) map[string]any {
		return map[string]any{"timestamp": stamp.Unix(), "data": data}
	}
	packet := map[string]any{"_sn": "D", "_updated_at": now.Format(time.RFC3339), "ac": group(now, map[string]any{"ac_output_voltage": 0}), "sys": group(now, map[string]any{"work_state": 0}), "bms": group(now, map[string]any{"bms_online": 1})}
	put := func(key string) {
		raw, err := json.Marshal(packet)
		require.NoError(t, err)
		require.NoError(t, srv.Set(key+":D", string(raw)))
	}
	put("realtime:last_valid")
	require.Error(t, p.checkACSample(ctx, "D", "ac_on"))
	require.NoError(t, p.checkACSample(ctx, "D", "query_config"))
	require.Error(t, p.CheckStopped(ctx, "D"))
	put("realtime:latest")
	require.NoError(t, p.checkACSample(ctx, "D", "ac_on"))
	require.NoError(t, p.CheckStopped(ctx, "D"))
	require.NoError(t, p.CheckBmsOnline(ctx, "D"))
	freshAC := packet["ac"]
	packet["ac"] = map[string]any{"data": map[string]any{"ac_output_voltage": 230}}
	put("realtime:latest")
	require.Error(t, p.checkACSample(ctx, "D", "ac_on"))
	packet["ac"] = freshAC
	packet["inverter_online"] = false
	put("realtime:latest")
	require.Error(t, p.checkACSample(ctx, "D", "ac_off"))
	delete(packet, "inverter_online")
	for _, delta := range []time.Duration{-7 * time.Minute, 3 * time.Minute} {
		packet["ac"] = group(now.Add(delta), map[string]any{"ac_output_voltage": 230})
		packet["sys"] = group(now.Add(delta), map[string]any{"work_state": 0})
		packet["bms"] = group(now.Add(delta), map[string]any{"bms_online": 1})
		put("realtime:latest")
		require.Error(t, p.checkACSample(ctx, "D", "scheduled_ac_off"))
		require.Error(t, p.CheckStopped(ctx, "D"))
		require.Error(t, p.CheckBmsOnline(ctx, "D"))
	}
	packet["bms"] = group(now, map[string]any{"bms_online": 0, "battery_soc": 70})
	put("realtime:latest")
	require.Error(t, p.CheckBmsOnline(ctx, "D"))
	packet["bms_summary"] = group(now, map[string]any{"bms_online": 1, "expires_at": now.Add(-time.Second).Format(time.RFC3339)})
	put("realtime:latest")
	require.Error(t, p.CheckBmsOnline(ctx, "D"))
}
