package service

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// Queue only when the device service explicitly reported offline. The list
// can also contain OTA envelopes, so never shorten an existing queue lifetime.
var enqueueOfflineCommand = redis.NewScript(`
local length = redis.call('RPUSH', KEYS[1], ARGV[1])
local ttl = redis.call('TTL', KEYS[1])
if length == 1 or (ttl >= 0 and ttl < 300) then
  redis.call('EXPIRE', KEYS[1], 300)
end
return length
`)

// Keep the audit row open for a delayed device receipt. A lost transport
// response cannot prove that the original task failed.
func (s *DeviceService) unconfirmedDelivery(ctx context.Context, taskID, reason string) (string, error) {
	_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "pending", reason)
	return taskID, NewCommandError(ErrDeliveryUnknown, reason, 503)
}

// A maintenance action is authorized for the device's current operating state.
// Never defer it until an arbitrary reconnect, even for older model catalogs.
func requiresLiveServiceAction(cmd string) bool {
	return cmd == "restart" || cmd == "self_test" || cmd == "fault_reset"
}

func (s *DeviceService) queueOfflineCommand(ctx context.Context, sn, taskID, cmd string, body []byte, scheduled bool) (string, error) {
	fail := func(reason string) (string, error) {
		_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "failed", reason)
		return "", NewCommandError(ErrDeviceOffline, reason, 503)
	}
	if scheduled || requiresLiveServiceAction(cmd) || requiresACSample(cmd) || cmd == "start_scheduled_grid_charge" || cmd == "start_scheduled_load_discharge" {
		return fail(fmt.Sprintf("设备 %s 已离线，当前命令未排队，请重新确认设备状态", sn))
	}
	if s.cache == nil {
		return fail("设备离线，离线队列不可用，命令未排队")
	}
	if err := enqueueOfflineCommand.Run(ctx, s.cache, []string{"device:cmd:queue:" + sn}, body).Err(); err != nil {
		// A lost Redis reply is ambiguous. Do not claim a retry is safe.
		return s.unconfirmedDelivery(ctx, taskID, "设备离线，排队结果未知，请查询原任务")
	}
	_ = s.repo.UpdateCommandLogStatus(ctx, taskID, "queued", fmt.Sprintf("设备 %s 离线，命令已排队等待发送", sn))
	return taskID, nil
}
