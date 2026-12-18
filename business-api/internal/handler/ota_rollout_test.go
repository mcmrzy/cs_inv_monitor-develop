package handler

import (
	"inv-api-server/internal/model"
	"testing"
)

func TestAppRolloutForm(t *testing.T) {
	for _, raw := range []string{"-1", "101", "3.14", "bad", ""} {
		if _, ok := parseAppRollout(raw); ok {
			t.Fatal("invalid percentage accepted", raw)
		}
	}
	for raw, want := range map[string]int{"0": 0, "10": 10, "100": 100} {
		if got, ok := parseAppRollout(raw); !ok || got != want {
			t.Fatalf("got %d for %q", got, raw)
		}
	}
}
func TestFirmwarePublishScope(t *testing.T) {
	for _, opts := range []model.FirmwarePublishOptions{
		{RolloutPercent: 101}, {RolloutPercent: -1}, {RolloutType: "invalid"}, {RolloutType: "device", RolloutTargets: ", ,"},
	} {
		if normalizeFirmwareScope(&opts) == nil {
			t.Fatal("invalid scope accepted", opts)
		}
	}
	opts := model.FirmwarePublishOptions{RolloutType: "device", RolloutTargets: "SN1, SN1，SN2"}
	if err := normalizeFirmwareScope(&opts); err != nil || opts.RolloutTargets != "SN1,SN2" || opts.RolloutPercent != 0 {
		t.Fatal(opts, err)
	}
}
