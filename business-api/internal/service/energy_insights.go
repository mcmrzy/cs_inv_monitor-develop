package service

import (
	"inv-api-server/internal/repository"
	"math"
	"time"
)

// Display estimates are kept separate from plan execution. A missing sample is not zero.
func addEnergyInsights(a *EnergyScheduleAdvice, now time.Time, zone *time.Location, cfg *repository.EnergyScheduleSettings, pvKW, soc, watts float64, hours []solarAdviceHour, load [24]float64) {
	local := now.In(zone)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	next := start.AddDate(0, 0, 1)
	solar := map[int64]float64{}
	if weatherFinite(pvKW, 0.001, 10000) {
		for _, h := range hours {
			if weatherFinite(h.radiation, 0, 1500) {
				solar[h.start.Unix()] = adviceForecastPV(pvKW, h.radiation)
			}
		}
	}
	// UTC-aligned forecast buckets can straddle local midnight.
	integrated := func(from, to time.Time, apply func(time.Time, float64, float64)) bool {
		for tick := from; tick.Before(to); {
			bucket := tick.Truncate(time.Hour)
			end := bucket.Add(time.Hour)
			if end.After(to) {
				end = to
			}
			kw, ok := solar[bucket.Unix()]
			if !ok {
				return false
			}
			apply(tick.In(zone), kw, end.Sub(tick).Hours())
			tick = end
		}
		return true
	}
	var total float64
	if integrated(start, next, func(_ time.Time, kw, duration float64) { total += kw * duration }) {
		a.TodayPV = &total
	}
	if cfg == nil || cfg.ReserveSOCPct == nil || cfg.BatteryCapacityKWh == nil || !weatherFinite(soc, 0, 100) || !weatherFinite(*cfg.BatteryCapacityKWh, 0.001, 10000) || !weatherFinite(*cfg.ReserveSOCPct, 0, 100) {
		return
	}
	const efficiency = 0.92
	cap := *cfg.BatteryCapacityKWh
	stored := cap * soc / 100
	floor := math.Min(stored, cap*(*cfg.ReserveSOCPct)/100)
	if weatherFinite(watts, 1, 1e8) {
		backup := (stored - floor) * efficiency * 1000 / watts
		a.BackupHours = &backup
	}
	until := time.Date(local.Year(), local.Month(), local.Day(), 6, 0, 0, 0, zone)
	if !until.After(now) {
		until = until.AddDate(0, 0, 1)
	}
	complete := integrated(now, until, func(hour time.Time, kw, duration float64) {
		delta := (kw - load[hour.Hour()]) * duration
		if delta > 0 {
			delta *= efficiency
		} else {
			delta /= efficiency
		}
		stored = math.Max(floor, math.Min(cap, stored+delta))
	})
	if complete && weatherFinite(stored, 0, cap) {
		pct := 100 * stored / cap
		a.NightSOC = &pct
	}
}

func addMonthEstimate(a *EnergyScheduleAdvice, cfg *repository.EnergyScheduleSettings, zone *time.Location, samples []repository.SolarOverlap) {
	if cfg == nil {
		return
	}
	rates := energyAdviceTariff(cfg.Tariff)
	if len(rates) == 0 {
		return
	}
	var total float64
	for _, sample := range samples {
		price := energyAdviceHourlyPrice(rates, sample.Start.In(zone))
		if !math.IsNaN(price) && weatherFinite(sample.KWh, 0, 1e6) {
			total += price * sample.KWh
			a.MonthSampleHours++
		}
	}
	if a.MonthSampleHours > 0 {
		a.MonthSaving = &total
		a.Currency = cfg.Tariff.Currency
	}
}

func liveLoadWatts(rt map[string]any, now time.Time) float64 {
	stamp, _ := rt["updated_at"].(string)
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || now.Sub(at) > 5*time.Minute || at.After(now.Add(time.Minute)) || rt["online"] != true {
		return math.NaN()
	}
	ac, _ := rt["ac"].(map[string]any)
	for _, raw := range []any{ac["output_power"], rt["load_power"], rt["ac_active_power"], rt["output_power"], rt["ac_power"]} {
		if w, ok := raw.(float64); ok && weatherFinite(w, 0, 1e8) {
			return w
		}
	}
	return math.NaN()
}
