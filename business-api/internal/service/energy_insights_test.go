package service

import (
	"inv-api-server/internal/repository"
	"math"
	"testing"
	"time"
)

func TestEnergyInsights(t *testing.T) {
	now := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	cfg, _, load := energyAdviceTestInputs(now)
	for i := range load {
		load[i] = 1
	}
	var hours []solarAdviceHour
	for i := 0; i < 24; i++ {
		hours = append(hours, solarAdviceHour{start: now.Add(time.Duration(i-1) * time.Hour), radiation: 0})
	}
	hours[12].radiation = 1000
	a := EnergyScheduleAdvice{}
	addEnergyInsights(&a, now, time.UTC, cfg, 5, 80, 1000, hours, load)
	if a.TodayPV == nil || *a.TodayPV != 4 || a.BackupHours == nil || math.Abs(*a.BackupHours-4.6) > 0.001 || a.NightSOC == nil || *a.NightSOC != 30 {
		t.Fatalf("%+v", a)
	}
	a = EnergyScheduleAdvice{}
	addEnergyInsights(&a, now, time.UTC, cfg, 5, math.NaN(), 0, hours[1:], load)
	if a.TodayPV != nil || a.BackupHours != nil || a.NightSOC != nil {
		t.Fatal("incomplete inputs must not be zero")
	}
	addMonthEstimate(&a, cfg, time.UTC, []repository.SolarOverlap{{Start: now, KWh: 3}})
	if a.MonthSaving == nil || math.Abs(*a.MonthSaving-0.6) > 0.0001 || a.MonthSampleHours != 1 {
		t.Fatal(a)
	}
}
