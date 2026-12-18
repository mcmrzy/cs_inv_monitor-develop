package service

import (
	"testing"
	"time"

	"inv-api-server/internal/repository"
)

func smartChargeFixture() (time.Time, *repository.EnergyScheduleSettings, []solarAdviceHour, [24]float64) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	reserve, capacity := 30.0, 10.0
	settings := &repository.EnergyScheduleSettings{
		ReserveSOCPct: &reserve, BatteryCapacityKWh: &capacity,
		SmartCharge: &repository.EnergySmartCharge{
			ReadyBy: "06:00", GridStart: "23:00", GridEnd: "06:00",
			MinimumSOCPct: 60, MaxChargeKW: 1.5,
		},
	}
	forecast := make([]solarAdviceHour, 36)
	for i := range forecast {
		forecast[i].start = now.Add(time.Duration(i) * time.Hour)
	}
	return now, settings, forecast, [24]float64{}
}

func TestSmartChargeStartsLateEnoughToReachTheTarget(t *testing.T) {
	now, settings, forecast, load := smartChargeFixture()
	result := planSmartEnergyCharge(now, time.UTC, settings, 5, 40, forecast, load, nil)
	if result.Status != "ready" || len(result.Suggestions) != 1 || result.ReadySOCPct == nil || *result.ReadySOCPct != 60 {
		t.Fatalf("expected 60 percent target: %+v", result)
	}
	charge := result.Suggestions[0]
	if !charge.StartAt.Equal(now.Add(4*time.Hour+33*time.Minute)) ||
		!charge.EndAt.Equal(now.Add(6*time.Hour)) || *charge.TargetSOCPct != 60 || charge.ReasonCode != "ready_by_target" {
		t.Fatalf("unexpected charge timing: %+v", charge)
	}
}

func TestSmartChargeUsesTheUsersDischargeWindow(t *testing.T) {
	now, settings, forecast, load := smartChargeFixture()
	settings.SmartCharge.MinimumSOCPct = 45
	load[7], load[8] = 1.5, 1.5
	periods := []map[string]interface{}{
		{"id": "morning", "action": "battery_discharge", "start": "07:00", "end": "09:00", "days": []int{5}, "reserve_soc_pct": 30},
	}
	result := planSmartEnergyCharge(now, time.UTC, settings, 5, 40, forecast, load, periods)
	if result.ReadySOCPct == nil || *result.ReadySOCPct != 63 || len(result.Suggestions) != 1 ||
		result.Suggestions[0].Action != "ac_charge" || result.Suggestions[0].ReasonCode != "scheduled_load_top_up" {
		t.Fatalf("forecast should add only the charging rule, leaving discharge in place: %+v", result)
	}
}

func TestSmartChargeSkipsWhenSolarWillCoverTheTarget(t *testing.T) {
	now, settings, forecast, load := smartChargeFixture()
	forecast[4].radiation = 900
	result := planSmartEnergyCharge(now, time.UTC, settings, 5, 40, forecast, load, nil)
	if result.Status != "ready" || len(result.Suggestions) != 0 || len(result.Notes) != 1 || result.Notes[0] != "forecast_covers_need" {
		t.Fatalf("solar should cover the charge: %+v", result)
	}
}

func TestSmartChargeKeepsManualPeriodsAndReportsAnUnreachableTarget(t *testing.T) {
	now, settings, forecast, load := smartChargeFixture()
	settings.SmartCharge.GridStart = "04:30"
	periods := []map[string]interface{}{
		{"id": "fixed", "action": "ac_charge", "start": "04:30", "end": "05:45", "days": []int{5}, "target_soc_pct": 50},
	}
	result := planSmartEnergyCharge(now, time.UTC, settings, 5, 40, forecast, load, periods)
	if result.Status != "limited" || len(result.Suggestions) != 0 || len(result.Notes) != 2 ||
		result.Notes[0] != "charge_window_insufficient" || result.Notes[1] != "conflicting_charge_window" {
		t.Fatalf("should keep manual time and report the shortfall: %+v", result)
	}
}

func TestSmartChargePrefersAConfirmedLowerTariffWithinTheWindow(t *testing.T) {
	now, settings, forecast, load := smartChargeFixture()
	settings.Tariff = &repository.EnergyTariff{Currency: "CNY", Confirmed: true, Bands: []repository.EnergyTariffBand{
		{Start: "00:00", End: "04:00", Price: 0.2},
		{Start: "04:00", End: "24:00", Price: 1.0},
	}}
	result := planSmartEnergyCharge(now, time.UTC, settings, 5, 40, forecast, load, nil)
	if len(result.Suggestions) != 1 || !result.Suggestions[0].EndAt.Equal(now.Add(4*time.Hour)) {
		t.Fatalf("should charge in the cheaper window: %+v", result)
	}
}
