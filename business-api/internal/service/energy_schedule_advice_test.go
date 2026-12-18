package service

import (
	"math"
	"testing"
	"time"

	"inv-api-server/internal/repository"
)

func TestEnergyAdviceDefersGridChargeWhenSolarCanSupplyEveningPeak(t *testing.T) {
	now := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	settings, forecast, load := energyAdviceTestInputs(now)
	for i := range forecast {
		if forecast[i].start.Hour() >= 10 && forecast[i].start.Hour() < 16 {
			forecast[i].radiation = 1000
		}
	}
	result := planEnergyAdvice(now, time.UTC, settings, 5, 40, forecast, load)
	if result.Status != "ready" || len(result.Suggestions) != 1 || result.Suggestions[0].Action != "battery_discharge" {
		t.Fatalf("want an evening discharge suggestion powered by the PV surplus, got %#v", result)
	}
}

func TestEnergyAdviceUsesLowTariffBeforePeakWithWeakSolar(t *testing.T) {
	now := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	settings, forecast, load := energyAdviceTestInputs(now)
	result := planEnergyAdvice(now, time.UTC, settings, 5, 40, forecast, load)
	if result.Status != "ready" || len(result.Suggestions) != 2 {
		t.Fatalf("want grid charging followed by battery discharge, got %#v", result)
	}
	charge, discharge := result.Suggestions[0], result.Suggestions[1]
	if charge.Action != "ac_charge" || discharge.Action != "battery_discharge" || charge.EndAt.After(discharge.StartAt) || *discharge.ReserveSOCPct != 30 || *charge.TargetSOCPct <= 40 {
		t.Fatalf("invalid suggestions: %#v", result.Suggestions)
	}
	if result.EstimatedSaving == nil || *result.EstimatedSaving <= 0 || result.Currency != "CNY" {
		t.Fatalf("expected positive modeled savings, got %#v", result)
	}
}

func TestEnergyAdviceDoesNotActOnUnconfirmedTariffOrStaleInputs(t *testing.T) {
	now := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	settings, forecast, load := energyAdviceTestInputs(now)
	settings.Tariff.Confirmed = false
	result := planEnergyAdvice(now, time.UTC, settings, 5, math.NaN(), forecast[1:], load)
	if result.Status != "limited" || len(result.Suggestions) != 0 || len(result.MissingInputs) != 3 {
		t.Fatalf("should report weather, tariff and SOC as missing: %#v", result)
	}
}

func energyAdviceTestInputs(now time.Time) (*repository.EnergyScheduleSettings, []solarAdviceHour, [24]float64) {
	reserve, capacity := 30.0, 10.0
	settings := &repository.EnergyScheduleSettings{
		ReserveSOCPct: &reserve, BatteryCapacityKWh: &capacity,
		Tariff: &repository.EnergyTariff{
			Confirmed: true, Currency: "CNY", Bands: []repository.EnergyTariffBand{
				{Start: "00:00", End: "06:00", Price: 0.2},
				{Start: "06:00", End: "18:00", Price: 0.4},
				{Start: "18:00", End: "22:00", Price: 1.2},
				{Start: "22:00", End: "00:00", Price: 0.4},
			},
		},
	}
	forecast := make([]solarAdviceHour, 24)
	var load [24]float64
	for i := range forecast {
		forecast[i].start = now.Add(time.Duration(i+1) * time.Hour)
		if i >= 18 && i < 22 {
			load[i] = 1.5
		}
	}
	return settings, forecast, load
}
