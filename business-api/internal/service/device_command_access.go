package service

import (
	"context"
	"inv-api-server/internal/repository"
	"strings"
	"time"
)

func commandCompatibility(c repository.CommandCapability, assigned, reported, firmware string) string {
	canonical := func(v string) string {
		v = strings.ToUpper(strings.TrimSpace(v))
		if v == "PWR2KH12H1" {
			return "2KU"
		}
		return v
	}
	a, b := canonical(assigned), canonical(reported)
	if a != "" && b != "" && b != "CS-MB-PANEL" && a != b {
		return "model_mismatch"
	}
	if c.MinFirmware != nil && strings.TrimSpace(*c.MinFirmware) != "" {
		actual, _, _ := strings.Cut(strings.TrimSpace(firmware), "-")
		minimum, _, _ := strings.Cut(strings.TrimSpace(*c.MinFirmware), "-")
		if actual == "" || CompareModuleVersion(actual, minimum) < 0 {
			return "firmware_too_old"
		}
	}
	if c.MinFirmware != nil && *c.MinFirmware == modbusSixBatteryFirmware && isBatterySettingCommand(c.CommandCode) {
		if b == "" || b == "CS-MB-PANEL" {
			return "protocol_unsupported"
		}
		if a != "6KU" || b != "6KU" {
			return "model_mismatch"
		}
		if !strings.HasSuffix(firmware, "-modbus-unified") && !strings.HasSuffix(firmware, "-modbus-full") {
			return "protocol_unsupported"
		}
	}
	return ""
}

func (s *DeviceService) DeviceCommandAccess(ctx context.Context, sn string, userID int64, admin bool) ([]repository.CommandCapability, error) {
	caps, err := s.GetControlCapabilitiesBySN(ctx, sn)
	if err != nil || len(caps) == 0 {
		return caps, err
	}
	canControl := admin || s.HasControlPermission(ctx, userID, sn)
	online := s.preconditionChecker == nil || s.preconditionChecker.CheckDeviceOnline(ctx, sn) == nil
	var acReady *bool
	permission := map[string]bool{}
	for i := range caps {
		c := &caps[i]
		allowed := canControl
		if !admin && allowed && c.PermissionCode != nil && *c.PermissionCode != "" {
			code := *c.PermissionCode
			if _, found := permission[code]; !found {
				resource, action, valid := splitCommandPermissionCode(code)
				permission[code] = valid && (s.permChecker == nil || s.permChecker.CheckPermission(userID, resource, action))
			}
			allowed = permission[code]
		}
		switch {
		case !allowed:
			c.DisabledReason = "permission_denied"
		case c.DisabledReason == "" && !c.IsEnabled:
			c.DisabledReason = "disabled"
		case c.DisabledReason == "" && (c.RequiresOnline || requiresLiveServiceAction(c.CommandCode)) && !online:
			c.DisabledReason = "offline"
		case c.DisabledReason == "" && requiresACSample(c.CommandCode) && s.preconditionChecker != nil:
			if acReady == nil {
				ready := acSampleReady(s.preconditionChecker.controlSnapshot(ctx, sn), time.Now())
				acReady = &ready
			}
			if !*acReady {
				c.DisabledReason = "stale_telemetry"
			}
		}
		executable := c.DisabledReason == ""
		c.CanExecute = &executable
	}
	return caps, nil
}
