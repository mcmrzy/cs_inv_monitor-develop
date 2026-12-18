package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"inv-api-server/internal/repository"
)

const adviceHourCount = 24

type EnergyAdviceSuggestion struct {
	Action        string    `json:"action"`
	StartAt       time.Time `json:"start_at"`
	EndAt         time.Time `json:"end_at"`
	TargetSOCPct  *float64  `json:"target_soc_pct,omitempty"`
	ReserveSOCPct *float64  `json:"reserve_soc_pct,omitempty"`
	MaxChargeKW   *float64  `json:"max_charge_kw,omitempty"`
	ReasonCode    string    `json:"reason_code"`
}

type EnergyScheduleAdvice struct {
	TodayPV          *float64                 `json:"forecast_today_kwh,omitempty"`
	BackupHours      *float64                 `json:"backup_hours,omitempty"`
	NightSOC         *float64                 `json:"night_soc_pct,omitempty"`
	MonthSaving      *float64                 `json:"month_saving,omitempty"`
	MonthSampleHours int                      `json:"month_sample_hours,omitempty"`
	GeneratedAt      time.Time                `json:"generated_at"`
	HorizonEnd       time.Time                `json:"horizon_end"`
	Timezone         string                   `json:"timezone"`
	Status           string                   `json:"status"`
	MissingInputs    []string                 `json:"missing_inputs"`
	Suggestions      []EnergyAdviceSuggestion `json:"suggestions"`
	EstimatedSaving  *float64                 `json:"estimated_saving,omitempty"`
	Currency         string                   `json:"currency,omitempty"`
	ForecastPVKWh    *float64                 `json:"forecast_pv_kwh,omitempty"`
	ForecastLoadKWh  *float64                 `json:"forecast_load_kwh,omitempty"`
	Notes            []string                 `json:"notes,omitempty"`
	ReadyAt          *time.Time               `json:"ready_at,omitempty"`
	ReadySOCPct      *int                     `json:"ready_soc_pct,omitempty"`
}

type solarAdviceHour struct {
	start     time.Time
	radiation float64
}

type solarAdviceCache struct {
	hours   []solarAdviceHour
	expires time.Time
}

type EnergyScheduleAdvisor struct {
	devices         *DeviceService
	stations        *StationService
	endpoint        string
	apiKey          string
	client          *http.Client
	mu              sync.Mutex
	solarByLocation map[string]solarAdviceCache
}

func NewEnergyScheduleAdvisor(devices *DeviceService, stations *StationService, endpoint, apiKey string, client *http.Client) *EnergyScheduleAdvisor {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &EnergyScheduleAdvisor{devices: devices, stations: stations, endpoint: endpoint, apiKey: apiKey, client: client, solarByLocation: make(map[string]solarAdviceCache)}
}

func (a *EnergyScheduleAdvisor) GetAdvice(ctx context.Context, sn, scheduleZone string, settings *repository.EnergyScheduleSettings, periods []map[string]interface{}) (EnergyScheduleAdvice, error) {
	return a.calculateAdvice(ctx, sn, scheduleZone, settings, periods, false)
}

func (a *EnergyScheduleAdvisor) GetDisplayAdvice(ctx context.Context, sn, scheduleZone string, settings *repository.EnergyScheduleSettings, periods []map[string]interface{}) (EnergyScheduleAdvice, error) {
	return a.calculateAdvice(ctx, sn, scheduleZone, settings, periods, true)
}

func (a *EnergyScheduleAdvisor) calculateAdvice(ctx context.Context, sn, scheduleZone string, settings *repository.EnergyScheduleSettings, periods []map[string]interface{}, display bool) (EnergyScheduleAdvice, error) {
	now := time.Now().UTC()
	device, err := a.devices.GetBySN(ctx, sn)
	if err != nil {
		return EnergyScheduleAdvice{}, err
	}
	if device == nil {
		return EnergyScheduleAdvice{}, fmt.Errorf("device unavailable")
	}
	stationZone := device.Timezone
	var latitude, longitude, pvKW float64
	var locationOK bool
	if device.StationID != nil {
		station, err := a.stations.GetByID(ctx, *device.StationID)
		if err != nil {
			return EnergyScheduleAdvice{}, err
		}
		if station != nil {
			if station.Timezone != "" {
				stationZone = station.Timezone
			}
			latitude, longitude = station.Latitude, station.Longitude
			locationOK = (latitude != 0 || longitude != 0) && weatherFinite(latitude, -90, 90) && weatherFinite(longitude, -180, 180)
		}
	}
	if scheduleZone != "" {
		stationZone = scheduleZone
	}
	zone, zoneErr := time.LoadLocation(stationZone)
	if zoneErr != nil || stationZone == "" || stationZone == "Local" {
		zone = time.UTC
		zoneErr = fmt.Errorf("station timezone unavailable")
	}
	if settings != nil && settings.PVCapacityKW != nil {
		pvKW = *settings.PVCapacityKW
	}
	var forecast []solarAdviceHour
	if locationOK && zoneErr == nil {
		forecast = a.solarForecast(ctx, latitude, longitude, now)
	}
	realtime, realtimeErr := a.devices.GetRealtimeData(ctx, sn)
	soc := math.NaN()
	if realtimeErr == nil {
		soc = energyAdviceSOC(realtime, now)
	}
	local := now.In(zone)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	history, _ := a.devices.repo.EnergyAdviceLoadHistory(ctx, sn, today.AddDate(0, 0, -28), today)
	load := energyAdviceLoadProfile(history, zone)
	var result EnergyScheduleAdvice
	if settings != nil && settings.SmartCharge != nil {
		result = planSmartEnergyCharge(now, zone, settings, pvKW, soc, forecast, load, periods)
	} else {
		result = planEnergyAdvice(now, zone, settings, pvKW, soc, forecast, load)
	}
	if display && zoneErr == nil {
		addEnergyInsights(&result, now, zone, settings, pvKW, soc, liveLoadWatts(realtime, now), forecast, load)
		if settings != nil && len(energyAdviceTariff(settings.Tariff)) > 0 {
			first := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone)
			if samples, err := a.devices.repo.SolarOverlapHistory(ctx, sn, first, now); err == nil {
				addMonthEstimate(&result, settings, zone, samples)
			}
		}
	}
	if !locationOK {
		result.MissingInputs = append(result.MissingInputs, "station_location")
	}
	if zoneErr != nil {
		result.MissingInputs = append(result.MissingInputs, "station_timezone")
	}
	return result, ctx.Err()
}

func energyAdviceSOC(realtime map[string]interface{}, now time.Time) float64 {
	if bms, ok := realtime["bms_summary"].(map[string]interface{}); ok {
		if soc, ok := bms["soc"].(float64); ok && bms["bms_online"] == float64(1) && bms["layout"] == float64(0) && weatherFinite(soc, 0, 100) {
			return soc
		}
		return math.NaN()
	}
	stamp, _ := realtime["updated_at"].(string)
	readAt, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || readAt.After(now.Add(time.Minute)) || now.Sub(readAt) > 5*time.Minute {
		return math.NaN()
	}
	if soc, ok := realtime["battery_soc"].(float64); ok && weatherFinite(soc, 0, 100) {
		return soc
	}
	return math.NaN()
}

func energyAdviceLoadProfile(history []repository.EnergyAdviceLoadHour, zone *time.Location) [24]float64 {
	var samples [24][]float64
	for _, row := range history {
		hour := row.Start.In(zone).Hour()
		samples[hour] = append(samples[hour], row.KW)
	}
	var load [24]float64
	for hour, values := range samples {
		load[hour] = math.NaN()
		if len(values) < 3 {
			continue
		}
		sort.Float64s(values)
		load[hour] = (values[(len(values)-1)/2] + values[len(values)/2]) / 2
	}
	return load
}

func (a *EnergyScheduleAdvisor) solarForecast(ctx context.Context, lat, lon float64, now time.Time) []solarAdviceHour {
	key := fmt.Sprintf("%.3f/%.3f", lat, lon)
	a.mu.Lock()
	cached := a.solarByLocation[key]
	a.mu.Unlock()
	if now.Before(cached.expires) {
		return cached.hours
	}
	endpoint, err := url.Parse(a.endpoint)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || (endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (endpoint.Hostname() == "localhost" || endpoint.Hostname() == "127.0.0.1"))) {
		return nil
	}
	query := endpoint.Query()
	query.Set("latitude", strconv.FormatFloat(lat, 'f', 3, 64))
	query.Set("longitude", strconv.FormatFloat(lon, 'f', 3, 64))
	query.Set("hourly", "shortwave_radiation")
	query.Set("timezone", "UTC")
	query.Set("timeformat", "unixtime")
	query.Set("forecast_days", "3")
	query.Set("past_days", "1")
	if a.apiKey != "" {
		query.Set("apikey", a.apiKey)
	}
	endpoint.RawQuery = query.Encode()
	requestContext, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil
	}
	response, err := a.client.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	var envelope struct {
		Hourly struct {
			Time      []int64    `json:"time"`
			Radiation []*float64 `json:"shortwave_radiation"`
		} `json:"hourly"`
		Units struct {
			Radiation string `json:"shortwave_radiation"`
		} `json:"hourly_units"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 32_769))
	if err != nil || len(body) > 32_768 || json.Unmarshal(body, &envelope) != nil || envelope.Units.Radiation != "W/m²" || len(envelope.Hourly.Time) != len(envelope.Hourly.Radiation) {
		return nil
	}
	hours := make([]solarAdviceHour, 0, len(envelope.Hourly.Time))
	for i, stamp := range envelope.Hourly.Time {
		if radiation := envelope.Hourly.Radiation[i]; radiation != nil && weatherFinite(*radiation, 0, 1500) {
			// The forecast value represents the hour ending at its reported instant.
			hours = append(hours, solarAdviceHour{start: time.Unix(stamp, 0).UTC().Add(-time.Hour), radiation: *radiation})
		}
	}
	if len(energyAdviceForecastWindow(now, hours)) != adviceHourCount {
		return nil
	}
	a.mu.Lock()
	if len(a.solarByLocation) >= 128 {
		for stale := range a.solarByLocation {
			delete(a.solarByLocation, stale)
			break
		}
	}
	a.solarByLocation[key] = solarAdviceCache{hours: hours, expires: now.Add(30 * time.Minute)}
	a.mu.Unlock()
	return hours
}

func energyAdviceForecastWindow(now time.Time, forecast []solarAdviceHour) []solarAdviceHour {
	first := now.Truncate(time.Hour).Add(time.Hour)
	for index, hour := range forecast {
		if hour.start.Equal(first) && len(forecast)-index >= adviceHourCount {
			result := forecast[index : index+adviceHourCount]
			for i, next := range result {
				if !next.start.Equal(first.Add(time.Duration(i)*time.Hour)) || !weatherFinite(next.radiation, 0, 1500) {
					return nil
				}
			}
			return result
		}
	}
	return nil
}

func energyAdviceTariff(tariff *repository.EnergyTariff) []float64 {
	if tariff == nil || !tariff.Confirmed || strings.TrimSpace(tariff.Currency) == "" || len(tariff.Bands) == 0 {
		return nil
	}
	prices := make([]float64, 24*60)
	for i := range prices {
		prices[i] = math.NaN()
	}
	for _, band := range tariff.Bands {
		first, e1 := energyMinute(band.Start, false)
		last, e2 := energyMinute(band.End, true)
		if e1 != nil || e2 != nil || !weatherFinite(band.Price, 0, 10000) || first == last {
			return nil
		}
		if last < first {
			last += len(prices)
		}
		for minute := first; minute < last; minute++ {
			slot := minute % len(prices)
			if !math.IsNaN(prices[slot]) {
				return nil
			}
			prices[slot] = band.Price
		}
	}
	return prices
}

func energyAdviceHourlyPrice(prices []float64, start time.Time) float64 {
	// A full forecast hour must fit a single tariff band, including any clock change.
	price := prices[start.Hour()*60+start.Minute()]
	for offset := time.Minute; offset < time.Hour; offset += time.Minute {
		minute := start.Add(offset)
		if prices[minute.Hour()*60+minute.Minute()] != price {
			return math.NaN()
		}
	}
	return price
}

func planEnergyAdvice(now time.Time, zone *time.Location, settings *repository.EnergyScheduleSettings, pvKW, soc float64, forecast []solarAdviceHour, load [24]float64) EnergyScheduleAdvice {
	result := EnergyScheduleAdvice{
		GeneratedAt: now, HorizonEnd: now.Truncate(time.Hour).Add((adviceHourCount + 1) * time.Hour), Timezone: zone.String(),
		Status: "limited", MissingInputs: []string{}, Suggestions: []EnergyAdviceSuggestion{},
	}
	if settings == nil {
		settings = &repository.EnergyScheduleSettings{}
	}
	hours := energyAdviceForecastWindow(now, forecast)
	if len(hours) == 0 {
		result.MissingInputs = append(result.MissingInputs, "hourly_solar_forecast")
	}
	if !weatherFinite(pvKW, 0.001, 10000) {
		result.MissingInputs = append(result.MissingInputs, "pv_capacity")
	} else if len(hours) > 0 {
		var total float64
		for _, hour := range hours {
			total += adviceForecastPV(pvKW, hour.radiation)
		}
		result.ForecastPVKWh = &total
	}
	if !weatherFinite(soc, 0, 100) {
		result.MissingInputs = append(result.MissingInputs, "current_soc")
	}
	if settings.ReserveSOCPct == nil || !weatherFinite(*settings.ReserveSOCPct, 0, 100) {
		result.MissingInputs = append(result.MissingInputs, "backup_reserve")
	}
	if settings.BatteryCapacityKWh == nil || !weatherFinite(*settings.BatteryCapacityKWh, 0.001, 10000) {
		result.MissingInputs = append(result.MissingInputs, "battery_capacity")
	}
	var totalLoad float64
	for _, kw := range load {
		totalLoad += kw
	}
	if math.IsNaN(totalLoad) {
		result.MissingInputs = append(result.MissingInputs, "load_history")
	} else {
		result.ForecastLoadKWh = &totalLoad
	}
	prices := energyAdviceTariff(settings.Tariff)
	if len(prices) == 0 {
		result.MissingInputs = append(result.MissingInputs, "confirmed_tariff")
	}
	if len(result.MissingInputs) > 0 {
		return result
	}
	result.Status = "ready"
	capacity := *settings.BatteryCapacityKWh
	reservePct := math.Ceil(*settings.ReserveSOCPct)
	reserve := capacity * reservePct / 100
	// Representative one-way conversion loss for this estimate. Device firmware
	// still determines real power limits and observes BMS and grid constraints.
	const efficiency = 0.92
	const economicMargin = 1.1
	var hourlyPrice, deficit, surplus [adviceHourCount]float64
	cheapest, peakPrice := math.Inf(1), math.Inf(-1)
	for i, hour := range hours {
		local := hour.start.In(zone)
		price := energyAdviceHourlyPrice(prices, local)
		_, startOffset := local.Zone()
		_, endOffset := local.Add(time.Hour).Zone()
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		if startOffset != endOffset || !energyWallTime(day, local.Hour()*60+local.Minute(), zone).Equal(local) {
			price = math.NaN()
		}
		hourlyPrice[i] = price
		pv := adviceForecastPV(pvKW, hour.radiation)
		deficit[i] = math.Max(0, load[local.Hour()]-pv)
		surplus[i] = math.Max(0, pv-load[local.Hour()])
		if !math.IsNaN(price) {
			cheapest = math.Min(cheapest, price)
			if deficit[i] > 0 {
				peakPrice = math.Max(peakPrice, price)
			}
		}
	}
	if peakPrice <= cheapest {
		return result
	}
	peakStart, peakEnd := 0, 0
	var peakNeed float64
	for start := 0; start < len(hours); start++ {
		if hourlyPrice[start] != peakPrice || deficit[start] == 0 {
			continue
		}
		end, need := start, 0.0
		for end < len(hours) && hourlyPrice[end] == peakPrice && deficit[end] > 0 {
			need += deficit[end]
			end++
		}
		if need > peakNeed {
			peakStart, peakEnd, peakNeed = start, end, need
		}
		start = end - 1
	}
	if peakNeed == 0 {
		return result
	}
	var before [adviceHourCount + 1]float64
	before[0] = capacity * soc / 100
	for i := 0; i < peakStart; i++ {
		used := math.Min(deficit[i]/efficiency, math.Max(0, before[i]-reserve))
		before[i+1] = math.Min(capacity, before[i]-used+surplus[i]*efficiency)
	}
	stored := math.Max(0, before[peakStart]-reserve)
	shortage := math.Max(0, peakNeed/efficiency-stored)
	var savings float64
	var bestCharge *EnergyAdviceSuggestion
	for start := 0; start < peakStart && shortage > 0; start++ {
		price := hourlyPrice[start]
		if math.IsNaN(price) || price*economicMargin >= peakPrice*efficiency*efficiency || price >= peakPrice {
			continue
		}
		end := start + 1
		for end < peakStart && hourlyPrice[end] == price {
			end++
		}
		// An estimate with a capped nominal 0.2C rate. The configured battery
		// and real-time BMS limits may allow less power on the device.
		targetEnergy := math.Min(capacity*0.95, math.Max(reserve+shortage, before[start]+shortage))
		added := math.Min(math.Max(0, targetEnergy-before[start]), float64(end-start)*capacity*0.2*efficiency)
		charged := before[start]
		for i := start; i < peakStart; i++ {
			if i < end {
				charged += math.Min(added/float64(end-start), math.Max(0, targetEnergy-charged))
			} else {
				charged -= math.Min(deficit[i]/efficiency, math.Max(0, charged-reserve))
			}
			charged = math.Min(capacity, charged+surplus[i]*efficiency)
		}
		shifted := math.Min(shortage, math.Max(0, charged-before[peakStart]))
		gain := shifted*efficiency*peakPrice - added/efficiency*price
		if gain > savings && shifted > 0.05 {
			savings = gain
			targetPct := math.Ceil(100 * math.Min(targetEnergy, before[start]+added) / capacity)
			bestCharge = &EnergyAdviceSuggestion{Action: "ac_charge", StartAt: hours[start].start,
				EndAt: hours[end-1].start.Add(time.Hour), TargetSOCPct: &targetPct, ReasonCode: "low_tariff_before_peak"}
		}
		start = end - 1
	}
	if bestCharge != nil {
		result.Suggestions = append(result.Suggestions, *bestCharge)
		result.EstimatedSaving = &savings
		result.Currency = settings.Tariff.Currency
	}
	if stored > 0.05 || bestCharge != nil {
		result.Suggestions = append(result.Suggestions, EnergyAdviceSuggestion{Action: "battery_discharge",
			StartAt: hours[peakStart].start, EndAt: hours[peakEnd-1].start.Add(time.Hour),
			ReserveSOCPct: &reservePct, ReasonCode: "peak_tariff_use_battery"})
	}
	return result
}

func adviceForecastPV(capacityKW, radiation float64) float64 {
	// GHI with a fixed performance factor is a coarse estimate until a site's
	// measured PV output can calibrate for panel orientation and shading.
	return math.Min(capacityKW, capacityKW*radiation*0.8/1000)
}
