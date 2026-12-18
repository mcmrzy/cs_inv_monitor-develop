package repository

import (
	"inv-api-server/internal/model"
	"testing"
)

func TestCVTEEligibility(t *testing.T) {
	f := model.Firmware{TargetChip: "dsp", Model: "6KU", Version: "1.1.9-1.1.18-cvte6p", ReleaseStatus: model.FirmwareReleasePublished, Status: 1}
	v := otaDeviceMetadata{Model: "6KU", FirmwareEsp: "0.6.44-modbus-unified"}
	reason := func() string { return OTAEligibilityReason(evaluateFirmwareForDevice(v, &f, "bench")) }
	if !validReleaseProfile(&f) || reason() != "cvte_panel_update_required" {
		t.Fatal(reason())
	}
	v.FirmwareEsp = "0.6.45-modbus-unified"
	if reason() != "firmware_signature_required" {
		t.Fatal(reason())
	}
	f.Model = "3KU"
	if validReleaseProfile(&f) || reason() != "firmware_incompatible" {
		t.Fatal(reason())
	}
	f.Model = "6KU"
	f.TargetChip = "esp"
	if validReleaseProfile(&f) {
		t.Fatal("CVTE cannot use ESP target")
	}
}

func TestCVTEPanelMinimum(t *testing.T) {
	for name, version := range map[string]string{"2KU": "1.0.8-cvte2", "PWR2KH12H1": "1.0.8-cvte2", "3KU": "1.2.3-cvte3", "12KU": "5.1.29-cvte12"} {
		f := model.Firmware{TargetChip: "dsp", Model: name, Version: version, ReleaseStatus: model.FirmwareReleasePublished, Status: 1}
		v := otaDeviceMetadata{Model: name, FirmwareEsp: "0.6.75-modbus-unified"}
		reason := func() string { return OTAEligibilityReason(evaluateFirmwareForDevice(v, &f, "bench")) }
		if !validReleaseProfile(&f) || reason() != "cvte_panel_update_required" {
			t.Fatal(name, reason())
		}
		v.FirmwareEsp = "0.6.76-modbus-unified"
		if reason() != "firmware_signature_required" {
			t.Fatal(name, reason())
		}
		f.Version = "1.0.8"
		if validReleaseProfile(&f) {
			t.Fatal("unsigned fallback", name)
		}
		f.Version = "1.1.9-1.1.18-cvte6p"
		if validReleaseProfile(&f) {
			t.Fatal("cross-model", name)
		}
	}
}
