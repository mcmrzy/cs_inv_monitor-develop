package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

type WeatherForecastDay struct {
	Date        string  `json:"date"`
	TempMin     float64 `json:"temp_min"`
	TempMax     float64 `json:"temp_max"`
	WeatherCode int     `json:"weather_code"`
}
type WeatherForecastCurrent struct {
	Temperature float64 `json:"temperature"`
	WeatherCode int     `json:"weather_code"`
}
type WeatherForecast struct {
	UpdatedAt int64                  `json:"updated_at"`
	Current   WeatherForecastCurrent `json:"current"`
	Daily     []WeatherForecastDay   `json:"daily"`
}
type weatherForecastCache struct {
	value WeatherForecast
	until time.Time
}

// WeatherForecastProvider supports Open-Meteo-compatible commercial endpoints.
// Endpoint and API key are deployment configuration, never device-controlled.
type WeatherForecastProvider struct {
	endpoint, apiKey string
	client           *http.Client
	now              func() time.Time
	mu               sync.Mutex
	cache            map[string]weatherForecastCache
}

func NewWeatherForecastProvider(endpoint, apiKey string, client *http.Client) *WeatherForecastProvider {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &WeatherForecastProvider{endpoint: endpoint, apiKey: apiKey, client: client, now: time.Now, cache: make(map[string]weatherForecastCache)}
}
func weatherFinite(n, min, max float64) bool {
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= min && n <= max
}
func (p *WeatherForecastProvider) Fetch(ctx context.Context, lat, lon float64, tz string, days int) (WeatherForecast, error) {
	empty := WeatherForecast{}
	if !weatherFinite(lat, -90, 90) || !weatherFinite(lon, -180, 180) || (days != 1 && days != 7) {
		return empty, errors.New("invalid weather coordinates")
	}
	if tz == "" {
		tz = "auto"
	}
	if tz != "auto" {
		if _, err := time.LoadLocation(tz); err != nil {
			return empty, errors.New("invalid weather timezone")
		}
	}
	endpoint, err := url.Parse(p.endpoint)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || (endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (endpoint.Hostname() == "127.0.0.1" || endpoint.Hostname() == "localhost"))) {
		return empty, errors.New("weather provider is not configured")
	}
	now := p.now()
	key := fmt.Sprintf("%.4f/%.4f/%s/%d", lat, lon, tz, days)
	p.mu.Lock()
	cached, ok := p.cache[key]
	p.mu.Unlock()
	if ok && now.Before(cached.until) {
		return cached.value, nil
	}
	query := endpoint.Query()
	query.Set("latitude", strconv.FormatFloat(lat, 'f', 6, 64))
	query.Set("longitude", strconv.FormatFloat(lon, 'f', 6, 64))
	query.Set("current", "temperature_2m,weather_code")
	query.Set("daily", "temperature_2m_max,temperature_2m_min,weather_code")
	query.Set("forecast_days", strconv.Itoa(days))
	query.Set("timezone", tz)
	if p.apiKey != "" {
		query.Set("apikey", p.apiKey)
	}
	endpoint.RawQuery = query.Encode()
	job, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(job, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return empty, errors.New("weather request unavailable")
	}
	response, err := p.client.Do(req)
	if err != nil {
		return empty, errors.New("weather provider unavailable")
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 32769))
	if err != nil || len(body) > 32768 || response.StatusCode != http.StatusOK {
		return empty, errors.New("weather provider unavailable")
	}
	var result struct {
		Timezone string `json:"timezone"`
		Current  struct {
			Temperature *float64 `json:"temperature_2m"`
			Code        *int     `json:"weather_code"`
			Time        string   `json:"time"`
		} `json:"current"`
		Daily struct {
			Time []string   `json:"time"`
			High []*float64 `json:"temperature_2m_max"`
			Low  []*float64 `json:"temperature_2m_min"`
			Code []*int     `json:"weather_code"`
		} `json:"daily"`
	}
	if json.Unmarshal(body, &result) != nil || result.Current.Temperature == nil || result.Current.Code == nil ||
		!weatherFinite(*result.Current.Temperature, -100, 100) || *result.Current.Code < 0 || *result.Current.Code > 99 ||
		len(result.Daily.Time) != days || len(result.Daily.High) != days || len(result.Daily.Low) != days || len(result.Daily.Code) != days {
		return empty, errors.New("invalid weather provider response")
	}
	zone, err := time.LoadLocation(result.Timezone)
	if err != nil {
		return empty, errors.New("invalid weather provider timezone")
	}
	measured, err := time.ParseInLocation("2006-01-02T15:04", result.Current.Time, zone)
	if err != nil || measured.After(now.Add(5*time.Minute)) || now.Sub(measured) > 3*time.Hour {
		return empty, errors.New("stale weather provider response")
	}
	forecast := WeatherForecast{UpdatedAt: measured.Unix(), Current: WeatherForecastCurrent{*result.Current.Temperature, *result.Current.Code}, Daily: make([]WeatherForecastDay, days)}
	today := now.In(zone).Format("2006-01-02")
	if result.Daily.Time[0] != today {
		return empty, errors.New("stale weather forecast")
	}
	for i := 0; i < days; i++ {
		date, err := time.Parse("2006-01-02", result.Daily.Time[i])
		if err != nil || result.Daily.High[i] == nil || result.Daily.Low[i] == nil || result.Daily.Code[i] == nil ||
			!weatherFinite(*result.Daily.High[i], -100, 100) || !weatherFinite(*result.Daily.Low[i], -100, 100) ||
			*result.Daily.Low[i] > *result.Daily.High[i] || *result.Daily.Code[i] < 0 || *result.Daily.Code[i] > 99 {
			return empty, errors.New("invalid weather forecast")
		}
		if i > 0 {
			previous, _ := time.Parse("2006-01-02", result.Daily.Time[i-1])
			if !date.Equal(previous.AddDate(0, 0, 1)) {
				return empty, errors.New("invalid weather forecast sequence")
			}
		}
		forecast.Daily[i] = WeatherForecastDay{result.Daily.Time[i], *result.Daily.Low[i], *result.Daily.High[i], *result.Daily.Code[i]}
	}
	p.mu.Lock()
	if len(p.cache) >= 128 {
		for k := range p.cache {
			delete(p.cache, k)
			break
		}
	}
	p.cache[key] = weatherForecastCache{forecast, now.Add(10 * time.Minute)}
	p.mu.Unlock()
	return forecast, nil
}
