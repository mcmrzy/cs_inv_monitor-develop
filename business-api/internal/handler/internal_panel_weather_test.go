package handler

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"inv-api-server/internal/service"
)

type weatherDBFixture struct {
	calls           int
	failed, unknown bool
	args            []any
	query           string
	row             pgx.Row
}

func (d *weatherDBFixture) Exec(ctx context.Context, q string, args ...any) (pgconn.CommandTag, error) {
	d.calls++
	d.args = args
	d.query = q
	if d.failed {
		return pgconn.CommandTag{}, errors.New("storage offline")
	}
	if d.unknown {
		return pgconn.NewCommandTag("INSERT 0 0"), nil
	}
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}
func (d *weatherDBFixture) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unused")
}
func (d *weatherDBFixture) QueryRow(context.Context, string, ...any) pgx.Row { return d.row }
func weatherQueryFixture() panelWeatherQuery {
	return panelWeatherQuery{V: 1, SN: "MB00000000000001", RequestID: "0123456789abcdef", Epoch: 4, DeviceIP: "8.8.8.8", City: "Shanghai", Latitude: 31.2, Longitude: 121.4}
}
func weatherForecastFixture(now time.Time) map[string]any {
	dates := []string{}
	low := []float64{}
	high := []float64{}
	codes := []int{}
	for i := 0; i < 7; i++ {
		dates = append(dates, now.AddDate(0, 0, i).Format("2006-01-02"))
		low = append(low, 5)
		high = append(high, 15)
		codes = append(codes, 2)
	}
	return map[string]any{"timezone": "UTC", "current": map[string]any{"time": now.Format("2006-01-02T15:04"), "temperature_2m": 12.3, "weather_code": 2},
		"daily": map[string]any{"time": dates, "temperature_2m_min": low, "temperature_2m_max": high, "weather_code": codes}}
}
func TestPanelWeatherLocationAndSevenDayContract(t *testing.T) {
	now := time.Now().UTC()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(weatherForecastFixture(now))
	}))
	defer server.Close()
	provider := service.NewWeatherForecastProvider(server.URL, "", nil)
	store := new(weatherDBFixture)
	query := weatherQueryFixture()
	reply, err := buildPanelWeather(context.Background(), query, store, provider)
	if err != nil || reply.Status != "ok" || reply.Action != "weather" || reply.SN != query.SN || reply.RequestID != query.RequestID || reply.Epoch != query.Epoch || len(reply.Daily) != 7 {
		t.Fatalf("weather reply invalid: %v", err)
	}
	raw, _ := json.Marshal(reply)
	if len(raw) > 1800 || !strings.Contains(string(raw), `"current"`) || !strings.Contains(string(raw), `"updated_at"`) {
		t.Fatal("wire budget or DTO failed")
	}
	if store.calls != 1 || store.args[1] != query.DeviceIP || store.args[2] != query.City || strings.Contains(strings.ToLower(store.query), "update stations") {
		t.Fatal("device location persistence failed")
	}
}
func TestPanelWeatherRejectsInvalidLocationBeforeStorage(t *testing.T) {
	provider := service.NewWeatherForecastProvider("https://example.invalid", "", nil)
	for _, change := range []func(*panelWeatherQuery){
		func(q *panelWeatherQuery) { q.DeviceIP = "192.168.1.2" }, func(q *panelWeatherQuery) { q.DeviceIP = "127.0.0.1" },
		func(q *panelWeatherQuery) { q.DeviceIP = "100.64.0.1" }, func(q *panelWeatherQuery) { q.DeviceIP = "invalid" },
		func(q *panelWeatherQuery) { q.City = "" }, func(q *panelWeatherQuery) { q.City = "bad\ncity" }, func(q *panelWeatherQuery) { q.City = strings.Repeat("a", 65) },
		func(q *panelWeatherQuery) { q.Latitude = 91 }, func(q *panelWeatherQuery) { q.Latitude = math.NaN() },
		func(q *panelWeatherQuery) { q.Longitude = 181 }, func(q *panelWeatherQuery) { q.SN = "SHORT" }, func(q *panelWeatherQuery) { q.RequestID = "wrong" },
	} {
		query := weatherQueryFixture()
		change(&query)
		store := new(weatherDBFixture)
		reply, err := buildPanelWeather(context.Background(), query, store, provider)
		if err == nil || reply.Status != "error" || store.calls != 0 {
			t.Fatal("invalid device location accepted")
		}
	}
}
func TestPanelWeatherProviderFailureStillReportsCity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer server.Close()
	provider := service.NewWeatherForecastProvider(server.URL, "", nil)
	store := new(weatherDBFixture)
	reply, err := buildPanelWeather(context.Background(), weatherQueryFixture(), store, provider)
	if err == nil || reply.Status != "error" || store.calls != 1 || reply.WeatherForecast != nil {
		t.Fatal("provider failure invented weather or lost city")
	}
	for _, d := range []*weatherDBFixture{{failed: true}, {unknown: true}} {
		if _, err := buildPanelWeather(context.Background(), weatherQueryFixture(), d, provider); err == nil {
			t.Fatal("missing storage accepted")
		}
	}
}

type locationRowFixture struct{ err error }

func (r locationRowFixture) Scan(values ...any) error {
	if r.err != nil {
		return r.err
	}
	*values[0].(*string) = "MB00000000000001"
	*values[1].(*string) = "8.8.8.8"
	*values[2].(*string) = "Shanghai"
	*values[3].(*float64) = 31.2
	*values[4].(*float64) = 121.4
	*values[5].(*string) = "device-public-ip"
	*values[6].(*time.Time) = time.Unix(1800000000, 0)
	return nil
}
func TestReadDeviceIPLocationDTOAndMissing(t *testing.T) {
	store := &weatherDBFixture{row: locationRowFixture{}}
	location, err := readDeviceIPLocation(context.Background(), store, "MB00000000000001")
	if err != nil || location.City != "Shanghai" || location.Source != "device-public-ip" {
		t.Fatal("location DTO read failed")
	}
	store.row = locationRowFixture{pgx.ErrNoRows}
	location, err = readDeviceIPLocation(context.Background(), store, "unknown")
	if err != nil || location != nil {
		t.Fatal("missing location not represented as absent")
	}
}

type configuredCityRow struct{ city string }

func (r configuredCityRow) Scan(values ...any) error {
	if r.city == "" {
		return pgx.ErrNoRows
	}
	*values[0].(*string) = r.city
	*values[1].(*float64) = 39.9
	*values[2].(*float64) = 116.4
	return nil
}
func TestPanelWeatherPrefersConfiguredCity(t *testing.T) {
	now := time.Now().UTC()
	var lat string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lat = r.URL.Query().Get("latitude")
		_ = json.NewEncoder(w).Encode(weatherForecastFixture(now))
	}))
	defer server.Close()
	for _, tc := range []struct {
		configured, ip bool
		city, latitude string
		writes         int
	}{
		{true, true, "Beijing", "39.900000", 1},
		{true, false, "Beijing", "39.900000", 0},
		{false, true, "Shanghai", "31.200000", 1},
	} {
		q := weatherQueryFixture()
		q.PreferStation = true
		if !tc.ip {
			q.DeviceIP = ""
			q.City = ""
			q.Latitude = 0
			q.Longitude = 0
		}
		row := configuredCityRow{}
		if tc.configured {
			row.city = "Beijing"
		}
		store := &weatherDBFixture{row: row}
		// Use separate provider caches for the API calls under test.
		reply, err := buildPanelWeather(context.Background(), q, store, service.NewWeatherForecastProvider(server.URL, "", nil))
		if err != nil || reply.City != tc.city || (reply.Source == "station") != tc.configured || lat != tc.latitude || store.calls != tc.writes {
			t.Fatalf("wrong weather source for %+v: city=%s source=%s lat=%s writes=%d err=%v", tc, reply.City, reply.Source, lat, store.calls, err)
		}
	}
}
