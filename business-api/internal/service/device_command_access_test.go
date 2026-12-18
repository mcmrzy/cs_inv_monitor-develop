package service

import (
	"inv-api-server/internal/repository"
	"testing"
)

func TestDeviceCommandCompatibility(t *testing.T) {
	min := "0.4.53-modbus-full"
	c := repository.CommandCapability{IsEnabled: true, MinFirmware: &min}
	for _, tc := range []struct{ assigned, reported, fw, reason string }{
		{"2KU", "PWR2KH12H1", "0.6.15-modbus-unified", ""},
		{"6KU", "3KU", "0.6.15-modbus-unified", "model_mismatch"},
		{"6KU", "6KU", "0.4.49-modbus-full", "firmware_too_old"},
		{"6KU", "6KU", "", "firmware_too_old"},
		{"3KU", "CS-MB-PANEL", "0.5.0-modbus-full", ""},
	} {
		if got := commandCompatibility(c, tc.assigned, tc.reported, tc.fw); got != tc.reason {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}
