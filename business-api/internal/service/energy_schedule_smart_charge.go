package service

import (
	"math"
	"time"

	"inv-api-server/internal/repository"
)

const smartChargeEfficiency = 0.92

// planSmartEnergyCharge keeps the user's existing discharge rule in place and
// proposes only the additional grid energy needed to meet the next ready time.
func planSmartEnergyCharge(now time.Time, zone *time.Location, settings *repository.EnergyScheduleSettings, pvKW, soc float64, forecast []solarAdviceHour, load [24]float64, periods []map[string]interface{}) EnergyScheduleAdvice {
	result := EnergyScheduleAdvice{
		GeneratedAt: now, HorizonEnd: now.Add(24 * time.Hour), Timezone: zone.String(),
		Status: "limited", MissingInputs: []string{}, Suggestions: []EnergyAdviceSuggestion{},
	}
	smart := settings.SmartCharge
	if !weatherFinite(soc, 0, 100) {
		result.MissingInputs = append(result.MissingInputs, "current_soc")
	}
	if !weatherFinite(pvKW, 0.001, 100000) {
		result.MissingInputs = append(result.MissingInputs, "pv_capacity")
	}
	if settings.BatteryCapacityKWh == nil || !weatherFinite(*settings.BatteryCapacityKWh, 0.001, 100000) {
		result.MissingInputs = append(result.MissingInputs, "battery_capacity")
	}
	if settings.ReserveSOCPct == nil || !weatherFinite(*settings.ReserveSOCPct, 1, 100) {
		result.MissingInputs = append(result.MissingInputs, "backup_reserve")
	}
	rules, err := parseEnergyRules(periods)
	if err != nil || smart == nil || validateEnergySettings(settings) != nil {
		result.MissingInputs = append(result.MissingInputs, "smart_charge_settings")
		return result
	}
	if len(result.MissingInputs) > 0 {
		return result
	}

	y, m, d := now.In(zone).Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	readyMinute, _ := energyMinute(smart.ReadyBy, false)
	ready := energyWallTime(day, readyMinute, zone)
	if !ready.After(now) {
		ready = energyWallTime(day.AddDate(0, 0, 1), readyMinute, zone)
	}
	if ready.IsZero() || ready.After(result.HorizonEnd) {
		result.Notes = []string{"charge_window_insufficient"}
		return result
	}
	result.ReadyAt = &ready
	capacity := *settings.BatteryCapacityKWh
	reservePct := *settings.ReserveSOCPct
	var dischargeRules []energyRule
	for _, rule := range rules {
		if rule.Action == energyDischarge {
			dischargeRules = append(dischargeRules, rule)
		}
	}
	discharge := nextEnergyOccurrence(dischargeRules, zone, ready.Add(-time.Nanosecond))
	forecastEnd := ready
	if discharge != nil && discharge.at.Before(ready.Add(12*time.Hour)) {
		forecastEnd = discharge.end
		reservePct = math.Max(reservePct, float64(*discharge.rule.ReserveSOC))
		if forecastEnd.After(result.HorizonEnd) {
			result.HorizonEnd = forecastEnd
		}
	} else {
		discharge = nil
	}
	reserve := capacity * reservePct / 100
	first := now.Truncate(time.Minute).Add(time.Minute)
	var plannedNeed float64
	type interval struct {
		net, price        float64
		allowed, conflict bool
	}
	minutes := make([]interval, 0, int(ready.Sub(first)/time.Minute))
	radiation := make(map[int64]float64, len(forecast))
	for _, hour := range forecast {
		radiation[hour.start.Unix()] = hour.radiation
	}
	prices := energyAdviceTariff(settings.Tariff)
	gridStart, _ := energyMinute(smart.GridStart, false)
	gridEnd, _ := energyMinute(smart.GridEnd, true)

	// Existing rules are preserved. Exclude their occupied minutes, including
	// windows that started yesterday and continue into the current morning.
	blocked := make(map[int64]bool)
	for occurrence := nextEnergyOccurrence(rules, zone, first.Add(-24*time.Hour)); occurrence != nil && occurrence.at.Before(ready); {
		end := occurrence.end
		if !end.After(occurrence.at) {
			end = occurrence.at.Add(time.Minute)
		}
		for stamp := occurrence.at; stamp.Before(end) && stamp.Before(ready); stamp = stamp.Add(time.Minute) {
			blocked[stamp.Unix()] = true
		}
		occurrence = nextEnergyOccurrence(rules, zone, occurrence.at)
	}

	missingWeather, missingLoad := false, false
	for stamp := first; stamp.Before(forecastEnd); stamp = stamp.Add(time.Minute) {
		local := stamp.In(zone)
		solar, found := radiation[stamp.Truncate(time.Hour).Unix()]
		missingWeather = missingWeather || !found || !weatherFinite(solar, 0, 1500)
		draw := load[local.Hour()]
		missingLoad = missingLoad || !weatherFinite(draw, 0, 100000)
		net := (adviceForecastPV(pvKW, solar) - draw) / 60
		if net > 0 {
			net *= smartChargeEfficiency
		} else {
			net /= smartChargeEfficiency
		}
		if !stamp.Before(ready) {
			if discharge != nil && net < 0 {
				plannedNeed -= net
			}
			continue
		}
		wall := local.Hour()*60 + local.Minute()
		inGrid := (gridStart < gridEnd && wall >= gridStart && wall < gridEnd) ||
			(gridEnd < gridStart && (wall >= gridStart || wall < gridEnd))
		_, offset := local.Zone()
		_, nextOffset := local.Add(time.Minute).Zone()
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		inGrid = inGrid && offset == nextOffset && energyWallTime(day, wall, zone).Equal(stamp)
		var price float64
		if prices != nil {
			price = prices[wall]
		}
		minutes = append(minutes, interval{net: net, price: price, allowed: inGrid, conflict: blocked[stamp.Unix()]})
	}
	if missingWeather {
		result.MissingInputs = append(result.MissingInputs, "hourly_solar_forecast")
	}
	if missingLoad {
		result.MissingInputs = append(result.MissingInputs, "load_history")
	}
	if len(result.MissingInputs) > 0 {
		return result
	}

	target := math.Max(capacity*float64(smart.MinimumSOCPct)/100, reserve+plannedNeed)
	if target > capacity {
		result.Notes = append(result.Notes, "planned_discharge_not_covered")
	}
	targetPct := int(math.Min(100, math.Ceil(target/capacity*100-1e-9)))
	target = capacity * float64(targetPct) / 100
	result.ReadySOCPct = &targetPct
	before := make([]float64, len(minutes)+1)
	before[0] = capacity * soc / 100
	step := func(energy, net float64) float64 {
		if net < 0 {
			return energy - math.Min(-net, math.Max(0, energy-reserve))
		}
		return math.Min(capacity, energy+net)
	}
	for idx, minute := range minutes {
		before[idx+1] = step(before[idx], minute.net)
	}
	result.Status = "ready"
	if before[len(minutes)] >= target-1e-9 {
		result.Notes = append(result.Notes, "forecast_covers_need")
		return result
	}

	// Work back from the deadline to find the energy that each potential
	// charge end must leave in the battery after remaining solar and loads.
	needed := make([]float64, len(minutes)+1)
	needed[len(minutes)] = target
	for i := len(minutes) - 1; i >= 0; i-- {
		needed[i] = needed[i+1]
		net := minutes[i].net
		if net >= 0 || needed[i+1] > reserve+1e-9 {
			needed[i] = math.Max(0, needed[i+1]-net)
		}
	}

	rate := smart.MaxChargeKW * smartChargeEfficiency / 60
	bestCost := math.Inf(1)
	bestStart, bestEnd := -1, -1
	var bestSOC int
	var hasConflict bool
	for start := len(minutes) - 1; start >= 0; start-- {
		energy, cost := before[start], 0.0
		for end := start; end < len(minutes); end++ {
			minute := minutes[end]
			if !minute.allowed || minute.conflict || math.IsNaN(minute.price) {
				hasConflict = hasConflict || (minute.allowed && minute.conflict)
				break
			}
			energy = step(energy, minute.net)
			added := math.Min(rate, capacity-energy)
			energy += added
			cost += added / smartChargeEfficiency * minute.price
			goal := int(math.Ceil(needed[end+1]/capacity*100 - 1e-9))
			if goal > 100 || goal < 1 || energy < capacity*float64(goal)/100-1e-9 {
				continue
			}
			// Earlier solar surplus is already counted. Prefer the latest
			// feasible start when two windows have the same modeled cost.
			if cost < bestCost-1e-9 {
				bestStart, bestEnd, bestCost, bestSOC = start, end+1, cost, goal
			}
			break
		}
	}
	if bestStart < 0 {
		result.Status = "limited"
		result.Notes = append(result.Notes, "charge_window_insufficient")
		if hasConflict {
			result.Notes = append(result.Notes, "conflicting_charge_window")
		}
		return result
	}
	reason := "ready_by_target"
	if discharge != nil {
		reason = "scheduled_load_top_up"
	}
	chargeSOC := float64(bestSOC)
	result.Suggestions = append(result.Suggestions, EnergyAdviceSuggestion{
		Action: energyCharge, StartAt: first.Add(time.Duration(bestStart) * time.Minute),
		EndAt: first.Add(time.Duration(bestEnd) * time.Minute), TargetSOCPct: &chargeSOC,
		MaxChargeKW: &smart.MaxChargeKW, ReasonCode: reason,
	})
	return result
}
