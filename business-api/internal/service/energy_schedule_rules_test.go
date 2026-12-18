package service

import (
	"testing"
	"time"

	"inv-api-server/internal/repository"
)

func TestEnergyScheduleOvernightAndLegacy(t *testing.T) {
	start := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)
	periods := []map[string]interface{}{
		{"id": "old", "start": "22:30", "end": "23:00", "mode": "ac_off"},
		{"id": "charge", "start": "23:00", "end": "06:00", "action": "ac_charge", "days": []int{1}, "target_soc_pct": 60},
	}
	rules, err := parseEnergyRules(periods)
	if err != nil || len(rules) != 1 {
		t.Fatalf("unexpected rules: %v, %v", rules, err)
	}
	next := nextEnergyOccurrence(rules, time.UTC, start)
	if next == nil || !next.at.Equal(start.Add(time.Hour)) || !next.end.Equal(start.Add(8*time.Hour)) {
		t.Fatalf("unexpected occurrence: %+v", next)
	}
	periods = append(periods, map[string]interface{}{"id": "discharge", "start": "05:00", "end": "07:00", "action": "battery_discharge", "days": []int{2}, "reserve_soc_pct": 30})
	if _, err := parseEnergyRules(periods); err == nil {
		t.Fatal("overlapping windows were accepted")
	}
}

func TestEnergyScheduleOneTimeAndDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	rules, err := parseEnergyRules([]map[string]interface{}{
		{"id": "gap", "action": "ac_on", "date": "2026-03-08", "start": "02:30"},
		{"id": "fold", "action": "ac_on", "date": "2026-11-01", "start": "01:30"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if next := nextEnergyOccurrence(rules[:1], loc, time.Date(2026, 3, 8, 0, 0, 0, 0, loc)); next != nil {
		t.Fatalf("nonexistent wall time was moved to %v", next)
	}
	next := nextEnergyOccurrence(rules[1:], loc, time.Date(2026, 11, 1, 0, 0, 0, 0, loc))
	if next == nil || next.at.UTC().Hour() != 5 {
		t.Fatalf("expected first wall-clock occurrence: %v", next)
	}
	if again := nextEnergyOccurrence(rules[1:], loc, next.at); again != nil {
		t.Fatalf("one-time period repeated: %v", again)
	}
}

func TestEnergyTariffMustCoverDay(t *testing.T) {
	settings := &repository.EnergyScheduleSettings{Tariff: &repository.EnergyTariff{Currency: "CNY", Confirmed: true,
		Bands: []repository.EnergyTariffBand{{Start: "23:00", End: "07:00", Price: 0.4}, {Start: "07:00", End: "23:00", Price: 0.9}}}}
	if err := validateEnergySettings(settings); err != nil {
		t.Fatal(err)
	}
	settings.Tariff.Bands[1].End = "22:00"
	if err := validateEnergySettings(settings); err == nil {
		t.Fatal("tariff with a gap was accepted")
	}
}
