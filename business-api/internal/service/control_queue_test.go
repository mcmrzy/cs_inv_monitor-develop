package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"inv-api-server/internal/repository"
)

func TestOfflineDeliveryRequiresQueueConfirmation(t *testing.T) {
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	const key = "device:cmd:queue:SN001"
	for _, tc := range []struct {
		name string
		ttl  time.Duration
	}{
		{"new", 5 * time.Minute}, {"short", 5 * time.Minute}, {"ota", 24 * time.Hour}, {"persistent", 0}, {"absent", 0}, {"conflict", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mr := miniredis.RunT(t)
			var cache *redis.Client
			if tc.name != "absent" {
				cache = redis.NewClient(&redis.Options{Addr: mr.Addr()})
				defer cache.Close()
			}
			switch tc.name {
			case "short", "ota", "persistent":
				require.NoError(t, cache.RPush(ctx, key, "previous").Err())
				if tc.name == "short" {
					mr.SetTTL(key, time.Second)
				}
				if tc.name == "ota" {
					mr.SetTTL(key, 24*time.Hour)
				}
			case "conflict":
				require.NoError(t, mr.Set(key, "not a list"))
			}
			svc := NewDeviceService(repository.NewDeviceRepository(nil, nil), cache, nil, nil, server.URL, "", nil)
			cmd := &PreparedCommand{Command: "set_buzzer", TaskID: "queue-task", Params: map[string]any{"value": 1}, HasV2Spec: true, Args: []any{1}}
			start := time.Now().Unix()
			id, err := svc.SendPreparedCommand(ctx, "SN001", cmd)
			switch tc.name {
			case "absent":
				require.ErrorContains(t, err, "未排队")
				require.Empty(t, id)
				require.False(t, cmd.Queued)
			case "conflict":
				require.ErrorContains(t, err, ErrDeliveryUnknown)
				require.Equal(t, cmd.TaskID, id)
				require.False(t, cmd.Queued)
				require.Equal(t, "not a list", cache.Get(ctx, key).Val())
			default:
				require.NoError(t, err)
				require.True(t, cmd.Queued)
				require.Equal(t, cmd.TaskID, id)
				require.Equal(t, tc.ttl, mr.TTL(key))
				items, err := mr.List(key)
				require.NoError(t, err)
				if tc.name == "new" {
					require.Len(t, items, 1)
				} else {
					require.Len(t, items, 2)
					require.Equal(t, "previous", items[0])
				}
				var body map[string]any
				require.NoError(t, json.Unmarshal([]byte(items[len(items)-1]), &body))
				require.Equal(t, id, body["task_id"])
				require.Equal(t, cmd.Command, body["cmd"])
				require.Equal(t, []any{float64(1)}, body["args"])
				require.GreaterOrEqual(t, body["expires_at"].(float64), float64(start+300))
				require.LessOrEqual(t, body["expires_at"].(float64), float64(time.Now().Unix()+300))
			}
		})
	}
}

func TestLiveServiceActionsNeverQueueOnDisconnect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for _, action := range []string{"restart", "self_test", "fault_reset"} {
		t.Run(action, func(t *testing.T) {
			mr := miniredis.RunT(t)
			cache := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			defer cache.Close()
			svc := NewDeviceService(repository.NewDeviceRepository(nil, nil), cache, nil, nil, server.URL, "", nil)
			cmd := &PreparedCommand{Command: action, TaskID: "live-only"}
			id, err := svc.SendPreparedCommand(context.Background(), "SN001", cmd)
			require.ErrorContains(t, err, ErrDeviceOffline)
			require.Empty(t, id)
			require.False(t, cmd.Queued)
			require.False(t, mr.Exists("device:cmd:queue:SN001"))
			checker := &PreconditionChecker{cache: cache}
			require.ErrorContains(t, checker.CheckPrerequisites(context.Background(), "SN001", action, repository.CommandCapability{}), ErrDeviceOffline)
		})
	}
}

func TestLostHTTPResponsePreservesTask(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }))
	defer server.Close()
	mr := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer cache.Close()
	svc := NewDeviceService(repository.NewDeviceRepository(nil, nil), cache, nil, nil, server.URL, "", nil)
	cmd := &PreparedCommand{Command: "set_buzzer", TaskID: "lost-reply"}
	id, err := svc.SendPreparedCommand(context.Background(), "SN001", cmd)
	require.ErrorContains(t, err, ErrDeliveryUnknown)
	require.Equal(t, cmd.TaskID, id)
	require.False(t, cmd.Queued)
	require.False(t, mr.Exists("device:cmd:queue:SN001"))
}
