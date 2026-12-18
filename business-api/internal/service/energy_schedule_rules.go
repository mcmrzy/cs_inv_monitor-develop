package service

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"time"

	"inv-api-server/internal/repository"
	_ "time/tzdata"
)

const (
	energyACOn      = "ac_on"
	energyACOff     = "ac_off"
	energyCharge    = "ac_charge"
	energyDischarge = "battery_discharge"
	energyDate      = "2006-01-02"
)

var energyRuleID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")
var energyCurrency = regexp.MustCompile("^[A-Z]{3}$")

type energyRule struct {
	ID                    string   `json:"id"`
	Action                string   `json:"action"`
	Enabled               *bool    `json:"enabled"`
	Start                 string   `json:"start"`
	End                   string   `json:"end"`
	Days                  []int    `json:"days"`
	Date                  string   `json:"date"`
	TargetSOC             *int     `json:"target_soc_pct"`
	ReserveSOC            *int     `json:"reserve_soc_pct"`
	MaxChargeKW           *float64 `json:"max_charge_kw"`
	startMinute, duration int
}

type energyOccurrence struct {
	rule    energyRule
	at, end time.Time
}

func energyMinute(value string, allowEndOfDay bool) (int, error) {
	if value == "24:00" && allowEndOfDay {
		return 1440, nil
	}
	parsed, err := time.Parse("15:04", value)
	if err != nil || len(value) != 5 {
		return 0, fmt.Errorf("invalid time %q, expected HH:mm", value)
	}
	return parsed.Hour()*60 + parsed.Minute(), nil
}

func parseEnergyRules(periods []map[string]interface{}) ([]energyRule, error) {
	if len(periods) > 64 {
		return nil, fmt.Errorf("no more than 64 energy periods")
	}
	rules := make([]energyRule, 0, len(periods))
	ids := make(map[string]bool)
	for i, raw := range periods {
		if _, ok := raw["action"]; !ok {
			if _, legacy := raw["mode"].(string); legacy {
				continue
			}
			return nil, fmt.Errorf("period %d requires action", i+1)
		}
		payload, err := json.Marshal(raw)
		if err != nil {
			return nil, err
		}
		var rule energyRule
		if err := json.Unmarshal(payload, &rule); err != nil {
			return nil, fmt.Errorf("invalid period %d: %w", i+1, err)
		}
		if !energyRuleID.MatchString(rule.ID) || ids[rule.ID] {
			return nil, fmt.Errorf("invalid or duplicate period id at row %d", i+1)
		}
		ids[rule.ID] = true
		start, err := energyMinute(rule.Start, false)
		if err != nil {
			return nil, err
		}
		rule.startMinute = start
		rule.duration = 1
		if rule.MaxChargeKW != nil && (rule.Action != energyCharge || !weatherFinite(*rule.MaxChargeKW, 0.01, 1000)) {
			return nil, fmt.Errorf("invalid charge power for period %s", rule.ID)
		}
		switch rule.Action {
		case energyACOn, energyACOff:
			if rule.End != "" || rule.TargetSOC != nil || rule.ReserveSOC != nil {
				return nil, fmt.Errorf("%s only accepts a start time", rule.Action)
			}
		case energyCharge, energyDischarge:
			end, err := energyMinute(rule.End, true)
			if err != nil {
				return nil, err
			}
			if start == end {
				return nil, fmt.Errorf("period %s start and end are equal", rule.ID)
			}
			rule.duration = (end - start + 1440) % 1440
			if rule.duration == 0 {
				return nil, fmt.Errorf("period %s requires an end within 24 hours", rule.ID)
			}
			if rule.Action == energyCharge && (!validEnergyPercent(rule.TargetSOC) || rule.ReserveSOC != nil) {
				return nil, fmt.Errorf("period %s needs a charge target from 1 to 100", rule.ID)
			}
			if rule.Action == energyDischarge && (!validEnergyPercent(rule.ReserveSOC) || rule.TargetSOC != nil) {
				return nil, fmt.Errorf("period %s needs a reserve from 1 to 100", rule.ID)
			}
		default:
			return nil, fmt.Errorf("unsupported schedule action %q", rule.Action)
		}
		if rule.Date != "" {
			if _, err := time.Parse(energyDate, rule.Date); err != nil {
				return nil, fmt.Errorf("invalid period date %q", rule.Date)
			}
		} else if len(rule.Days) == 0 {
			return nil, fmt.Errorf("period %s requires a weekday or date", rule.ID)
		}
		seen := [8]bool{}
		for _, day := range rule.Days {
			if day < 1 || day > 7 || seen[day] {
				return nil, fmt.Errorf("invalid or duplicate weekday in period %s", rule.ID)
			}
			seen[day] = true
		}
		if rule.Enabled == nil || *rule.Enabled {
			rules = append(rules, rule)
		}
	}
	if err := rejectEnergyOverlap(rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func validEnergyPercent(p *int) bool { return p != nil && *p >= 1 && *p <= 100 }

func (r energyRule) on(day time.Time) bool {
	if r.Date != "" {
		return r.Date == day.Format(energyDate)
	}
	weekday := (int(day.Weekday())+6)%7 + 1
	for _, d := range r.Days {
		if d == weekday {
			return true
		}
	}
	return false
}

func rejectEnergyOverlap(rules []energyRule) error {
	monday := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	for i, a := range rules {
		for _, b := range rules[i+1:] {
			first, days := monday, 7
			if a.Date != "" {
				first, _ = time.Parse(energyDate, a.Date)
				days = 1
			} else if b.Date != "" {
				date, _ := time.Parse(energyDate, b.Date)
				first, days = date.AddDate(0, 0, -1), 3
			}
			for n := 0; n < days; n++ {
				day := first.AddDate(0, 0, n)
				if !a.on(day) {
					continue
				}
				for offset := -1; offset <= 1; offset++ {
					if !b.on(day.AddDate(0, 0, offset)) {
						continue
					}
					bStart := b.startMinute + 1440*offset
					if a.startMinute < bStart+b.duration && bStart < a.startMinute+a.duration {
						return fmt.Errorf("periods %s and %s overlap", a.ID, b.ID)
					}
				}
			}
		}
	}
	return nil
}

// energyWallTime resolves a station clock time, skips DST gaps and picks the
// first timestamp when a DST transition repeats a wall time.
func energyWallTime(day time.Time, minute int, loc *time.Location) time.Time {
	clock := day.Add(time.Duration(minute) * time.Minute)
	y, m, d := clock.Date()
	center := time.Date(y, m, d, clock.Hour(), clock.Minute(), 0, 0, loc)
	var first time.Time
	for _, sample := range []time.Time{center.Add(-6 * time.Hour), center, center.Add(6 * time.Hour)} {
		_, offset := sample.Zone()
		option := clock.Add(-time.Duration(offset) * time.Second).In(loc)
		if option.Format("2006-01-02T15:04") == clock.Format("2006-01-02T15:04") &&
			(first.IsZero() || option.Before(first)) {
			first = option
		}
	}
	return first
}

func nextEnergyOccurrence(rules []energyRule, loc *time.Location, after time.Time) *energyOccurrence {
	y, m, d := after.In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	var next *energyOccurrence
	for _, rule := range rules {
		first, days := today, 9
		if rule.Date != "" {
			first, _ = time.Parse(energyDate, rule.Date)
			days = 1
		}
		for n := 0; n < days; n++ {
			day := first.AddDate(0, 0, n)
			if !rule.on(day) {
				continue
			}
			at := energyWallTime(day, rule.startMinute, loc)
			if at.IsZero() || !at.After(after) || (next != nil && !at.Before(next.at)) {
				continue
			}
			end := at
			if rule.Action == energyCharge || rule.Action == energyDischarge {
				end = energyWallTime(day, rule.startMinute+rule.duration, loc)
				if !end.After(at) {
					continue
				}
			}
			next = &energyOccurrence{rule: rule, at: at, end: end}
			break
		}
	}
	return next
}

func validateEnergySettings(settings *repository.EnergyScheduleSettings) error {
	if settings == nil {
		return nil
	}
	valid := func(v *float64, min, max float64) bool {
		return v == nil || (!math.IsNaN(*v) && *v >= min && *v <= max)
	}
	if !valid(settings.ReserveSOCPct, 1, 100) || !valid(settings.PVCapacityKW, 0.01, 100000) ||
		!valid(settings.BatteryCapacityKWh, 0.01, 100000) {
		return fmt.Errorf("invalid energy settings")
	}
	if smart := settings.SmartCharge; smart != nil {
		_, readyErr := energyMinute(smart.ReadyBy, false)
		start, startErr := energyMinute(smart.GridStart, false)
		end, endErr := energyMinute(smart.GridEnd, true)
		if readyErr != nil || startErr != nil || endErr != nil || start == end ||
			smart.MinimumSOCPct < 1 || smart.MinimumSOCPct > 100 || !valid(&smart.MaxChargeKW, 0.01, 1000) {
			return fmt.Errorf("invalid smart charge target, window or power limit")
		}
	}
	if settings.Tariff == nil {
		return nil
	}
	tariff := settings.Tariff
	if !energyCurrency.MatchString(tariff.Currency) || len(tariff.Bands) == 0 || len(tariff.Bands) > 48 {
		return fmt.Errorf("invalid tariff currency or time bands")
	}
	var used [1440]bool
	covered := 0
	for _, band := range tariff.Bands {
		start, e1 := energyMinute(band.Start, false)
		end, e2 := energyMinute(band.End, true)
		if e1 != nil || e2 != nil || start == end || math.IsNaN(band.Price) || math.IsInf(band.Price, 0) ||
			band.Price < 0 || band.Price > 10000 {
			return fmt.Errorf("invalid tariff band")
		}
		if end < start {
			end += 1440
		}
		for minute := start; minute < end; minute++ {
			slot := minute % 1440
			if used[slot] {
				return fmt.Errorf("tariff bands overlap")
			}
			used[slot] = true
			covered++
		}
	}
	if covered != 1440 {
		return fmt.Errorf("tariff bands must cover the whole day")
	}
	return nil
}
