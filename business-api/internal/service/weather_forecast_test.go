package service

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func forecastFixture(now time.Time, days int) map[string]any {
	dates := []string{}
	low := []float64{}
	high := []float64{}
	codes := []int{}
	for i := 0; i < days; i++ {
		dates = append(dates, now.AddDate(0, 0, i).Format("2006-01-02"))
		low = append(low, float64(i)-3)
		high = append(high, float64(i)+8)
		codes = append(codes, i)
	}
	return map[string]any{"timezone": "UTC", "current": map[string]any{"time": now.Format("2006-01-02T15:04"), "temperature_2m": 12.3, "weather_code": 2},
		"daily": map[string]any{"time": dates, "temperature_2m_min": low, "temperature_2m_max": high, "weather_code": codes}}
}
func TestWeatherForecastSevenDaysCacheAndStationReuse(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 10, 0, 0, time.UTC)
	measured := now
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		days := 7
		if r.URL.Query().Get("forecast_days") == "1" {
			days = 1
		}
		if r.URL.Query().Get("apikey") != "unit-test-api-key" || !strings.Contains(r.URL.Query().Get("daily"), "weather_code") {
			t.Error("missing provider options")
		}
		_ = json.NewEncoder(w).Encode(forecastFixture(measured, days))
	}))
	defer server.Close()
	provider := NewWeatherForecastProvider(server.URL, "unit-test-api-key", nil)
	provider.now = func() time.Time { return now }
	first, err := provider.Fetch(context.Background(), 31.2, 121.4, "auto", 7)
	if err != nil || len(first.Daily) != 7 || first.Current.Temperature != 12.3 || first.Daily[0].TempMin != -3 || first.Daily[6].Date != "2026-11-12" {
		t.Fatalf("seven-day response invalid: %v", err)
	}
	if _, err = provider.Fetch(context.Background(), 31.2, 121.4, "auto", 7); err != nil || calls != 1 {
		t.Fatal("cache did not prevent repeat request")
	}
	today, err := provider.Fetch(context.Background(), 31.2, 121.4, "UTC", 1)
	if err != nil || len(today.Daily) != 1 || calls != 2 {
		t.Fatal("station one-day adapter failed")
	}
	now = now.Add(11 * time.Minute)
	if _, err = provider.Fetch(context.Background(), 31.2, 121.4, "auto", 7); err != nil || calls != 3 {
		t.Fatal("cache expiry did not fetch")
	}
}
func TestWeatherForecastRejectsOldIncompleteAndOversizedData(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 10, 0, 0, time.UTC)
	for _, name := range []string{"old-current", "old-forecast", "null-temperature", "six-days", "bad-order", "oversized", "http-error"} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fixture := forecastFixture(now, 7)
				switch name {
				case "old-current":
					fixture["current"].(map[string]any)["time"] = now.Add(-4 * time.Hour).Format("2006-01-02T15:04")
				case "old-forecast":
					fixture["daily"].(map[string]any)["time"].([]string)[0] = "2026-11-05"
				case "null-temperature":
					fixture["current"].(map[string]any)["temperature_2m"] = nil
				case "six-days":
					fixture = forecastFixture(now, 6)
				case "bad-order":
					fixture["daily"].(map[string]any)["time"].([]string)[2] = "2026-11-07"
				case "oversized":
					_, _ = w.Write([]byte(strings.Repeat(" ", 32769)))
					return
				case "http-error":
					w.WriteHeader(500)
					return
				}
				_ = json.NewEncoder(w).Encode(fixture)
			}))
			defer server.Close()
			provider := NewWeatherForecastProvider(server.URL, "", nil)
			provider.now = func() time.Time { return now }
			if _, err := provider.Fetch(context.Background(), 31, 121, "auto", 7); err == nil {
				t.Fatal("invalid response accepted")
			}
		})
	}
	provider := NewWeatherForecastProvider("https://example.invalid", "", nil)
	for _, lat := range []float64{91, math.NaN(), math.Inf(1)} {
		if _, err := provider.Fetch(context.Background(), lat, 1, "auto", 7); err == nil {
			t.Fatal("invalid coordinate accepted")
		}
	}
	if _, err := provider.Fetch(context.Background(), 1, 1, "auto", 2); err == nil {
		t.Fatal("invalid days accepted")
	}
}
func TestWeatherForecastDeadlineAndCredentialRedaction(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	provider := NewWeatherForecastProvider(server.URL, "unit-test-api-key", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := provider.Fetch(ctx, 31, 121, "auto", 7)
	if err == nil || strings.Contains(err.Error(), "unit-test-api-key") || time.Since(started) > time.Second {
		t.Fatal("deadline or redaction failed")
	}
}
