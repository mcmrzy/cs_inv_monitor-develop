package handler

import (
	"inv-api-server/internal/model"
	"testing"
	"time"
)

func TestConnectionDiagnosis(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		board, inv, bms bool
		age             int
		want            string
	}{
		{true, true, true, 0, "normal"}, {true, false, true, 0, "inverter_fault"}, {true, true, false, 0, "bms_fault"},
		{true, true, true, 360, "stale"}, {false, true, true, 0, "offline"},
	} {
		rt := map[string]any{"online": c.board, "inverter_online": c.inv, "bms_online": c.bms, "updated_at": now.Add(-time.Duration(c.age) * time.Second).Format(time.RFC3339)}
		if got := diagnose(rt, nil, now)["state"]; got != c.want {
			t.Errorf("%+v -> %v", c, got)
		}
	}
	rt := map[string]any{"online": true, "updated_at": now.Format(time.RFC3339), "dsp_online": true,
		"bms_summary": map[string]any{"bms_online": 0, "expires_at": now.Add(-time.Minute).Format(time.RFC3339)}}
	if got := diagnose(rt, nil, now); got["bms"] != "stale" || got["state"] != "stale" {
		t.Fatal(got)
	}
	if got := diagnose(map[string]any{"online": true}, nil, now)["state"]; got != "unknown" {
		t.Fatal(got)
	}
}

func TestDiagnosisUsesBoundModelAndNestedInfo(t *testing.T) {
	device := &model.Device{ModelID: 1, Model: "3KU", BoundModel: "2KU"}
	rt := map[string]any{"info": map[string]any{"data": map[string]any{"model": " PWR2KH12H1 ", "mac": "AA"}}}
	if got := diagnose(rt, device, time.Now()); got["model_match"] != true || got["mac"] != "AA" {
		t.Fatal(got)
	}
	device.ReportedModel = "3KU"
	if got := diagnose(rt, device, time.Now()); got["model_match"] != false {
		t.Fatal(got)
	}
	device.ReportedModel = "CS-MB-PANEL"
	if got := diagnose(rt, device, time.Now()); got["model_match"] != nil {
		t.Fatal(got)
	}
}
