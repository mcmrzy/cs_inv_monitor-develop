package service

import (
	"context"
	"encoding/json"
	"time"
)

// The board heartbeat and the latest valid historic cache are not proof that
// an individual channel is still refreshing. Only inspect the live snapshot.
func (p *PreconditionChecker) controlSnapshot(ctx context.Context, sn string) map[string]any {
	if p.cache == nil {
		return nil
	}
	raw, err := p.cache.Get(ctx, "realtime:latest:"+sn).Bytes()
	var rt map[string]any
	if err != nil || json.Unmarshal(raw, &rt) != nil {
		return nil
	}
	if value, ok := rt["_sn"].(string); ok && value != sn {
		return nil
	}
	return rt
}

func controlGroup(rt map[string]any, key string, now time.Time, ttl time.Duration) map[string]any {
	raw, present := rt[key]
	group, ok := raw.(map[string]any)
	if present && (!ok || group["timestamp"] == nil) {
		// A heartbeat or another channel may have refreshed the envelope.
		return nil
	}
	if !present {
		group = rt // Legacy flat snapshots have no per-channel timestamps.
	}
	stamp := group["timestamp"]
	if stamp == nil {
		stamp = rt["_timestamp"]
	}
	if stamp == nil {
		stamp = rt["_updated_at"]
	}
	if stamp == nil {
		stamp = rt["updated_at"]
	}
	var at time.Time
	switch v := stamp.(type) {
	case float64:
		if v > 1e12 {
			v /= 1000
		}
		if v < 1 || v >= 253402300800 {
			return nil
		}
		at = time.Unix(int64(v), 0)
	case string:
		at, _ = time.Parse(time.RFC3339Nano, v)
	}
	if at.IsZero() || now.Sub(at) > ttl || at.After(now.Add(time.Minute)) {
		return nil
	}
	if inner, ok := group["data"].(map[string]any); ok {
		return inner
	}
	return group
}

func requiresACSample(cmd string) bool {
	return isACOutputCommand(cmd) || cmd == "scheduled_ac_on" || cmd == "scheduled_ac_off"
}

func acSampleReady(rt map[string]any, now time.Time) bool {
	ac := controlGroup(rt, "ac", now, 5*time.Minute)
	if ac == nil {
		return false
	}
	sys := controlGroup(rt, "sys", now, 5*time.Minute)
	for _, source := range []map[string]any{rt, sys, ac} {
		for _, key := range []string{"inverter_online", "dsp_online", "modbus_online", "uart_online"} {
			switch source[key] {
			case false, float64(0), "0", "offline":
				return false
			}
		}
	}
	for _, key := range []string{"ac_output_on", "ac_on"} {
		if _, ok := ac[key].(bool); ok {
			return true
		}
	}
	for _, key := range []string{"ac_output_voltage", "ac_voltage", "output_voltage", "voltage"} {
		if v, ok := ac[key].(float64); ok && v >= 0 {
			return true
		}
	}
	for _, key := range []string{"output_power", "ac_power"} {
		if v, ok := ac[key].(float64); ok && v > 0 {
			return true
		}
	}
	return false
}

func (p *PreconditionChecker) checkACSample(ctx context.Context, sn, cmd string) error {
	if requiresACSample(cmd) && !acSampleReady(p.controlSnapshot(ctx, sn), time.Now()) {
		return NewCommandError("STALE_TELEMETRY", "交流输出数据缺失、通信异常或已过期，暂不能控制", 409)
	}
	return nil
}
