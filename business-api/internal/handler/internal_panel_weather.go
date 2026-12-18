package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/gin-gonic/gin"
	"inv-api-server/internal/model"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/response"
)

var panelWeatherSN = regexp.MustCompile(`^[A-Z0-9]{16}$`)
var panelWeatherID = regexp.MustCompile(`^[0-9a-f]{16}$`)

type panelWeatherQuery struct {
	V             int     `json:"v"`
	PreferStation bool    `json:"prefer_station"`
	SN            string  `json:"sn"`
	RequestID     string  `json:"request_id"`
	Epoch         uint32  `json:"epoch"`
	DeviceIP      string  `json:"device_ip"`
	City          string  `json:"city"`
	Latitude      float64 `json:"latitude"`
	Longitude     float64 `json:"longitude"`
}
type panelWeatherReply struct {
	V         int    `json:"v"`
	Action    string `json:"action"`
	SN        string `json:"sn"`
	RequestID string `json:"request_id"`
	Epoch     uint32 `json:"epoch"`
	Status    string `json:"status"`
	Source    string `json:"source,omitempty"`
	City      string `json:"city,omitempty"`
	DeviceIP  string `json:"device_ip,omitempty"`
	*service.WeatherForecast
}

func panelWeatherLocation(q panelWeatherQuery) model.DeviceIPLocation {
	return model.DeviceIPLocation{DeviceSN: q.SN, PublicIP: q.DeviceIP, City: q.City, Latitude: q.Latitude, Longitude: q.Longitude}
}
func panelWeatherValid(q panelWeatherQuery) bool {
	return q.V == 1 && panelWeatherSN.MatchString(q.SN) && panelWeatherID.MatchString(q.RequestID) &&
		(service.ValidDeviceIPLocation(panelWeatherLocation(q)) ||
			(q.PreferStation && q.DeviceIP == "" && q.City == "" && q.Latitude == 0 && q.Longitude == 0))
}

var panelWeatherProviderOnce sync.Once
var panelWeatherProvider *service.WeatherForecastProvider

func configuredPanelWeatherProvider() *service.WeatherForecastProvider {
	panelWeatherProviderOnce.Do(func() {
		endpoint := os.Getenv("PANEL_WEATHER_API_URL")
		if endpoint == "" {
			endpoint = os.Getenv("WEATHER_API_URL")
		}
		if endpoint == "" {
			endpoint = "https://api.open-meteo.com/v1/forecast"
		}
		provider := os.Getenv("PANEL_WEATHER_PROVIDER")
		if provider != "" && provider != "open-meteo" {
			endpoint = ""
		} // Never silently substitute another service.
		panelWeatherProvider = service.NewWeatherForecastProvider(endpoint, os.Getenv("PANEL_WEATHER_API_KEY"), nil)
	})
	return panelWeatherProvider
}
func savePanelLocation(ctx context.Context, db internalHandlerDB, q panelWeatherQuery) error {
	store := repository.NewDeviceIPLocationRepository(db)
	return service.NewDeviceLocationService(store).Report(ctx, panelWeatherLocation(q))
}

// The configured city comes from the device's assigned station. The IP
// estimate remains in its separate report, even when the station takes priority.
func configuredWeatherCity(ctx context.Context, db internalHandlerDB, sn string) (model.DeviceIPLocation, error) {
	var loc model.DeviceIPLocation
	err := db.QueryRow(ctx, `SELECT COALESCE(TRIM(s.city), ''), s.latitude, s.longitude
  FROM devices d JOIN stations s ON s.id=d.station_id
  WHERE d.sn=$1 AND d.deleted_at IS NULL AND s.deleted_at IS NULL
   AND s.latitude IS NOT NULL AND s.longitude IS NOT NULL
   AND (s.latitude <> 0 OR s.longitude <> 0)`, sn).Scan(&loc.City, &loc.Latitude, &loc.Longitude)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.DeviceIPLocation{}, nil
	}
	if err != nil {
		return model.DeviceIPLocation{}, err
	}
	if len(loc.City) > 64 || strings.IndexFunc(loc.City, unicode.IsControl) >= 0 ||
		!(loc.Latitude >= -90 && loc.Latitude <= 90 && loc.Longitude >= -180 && loc.Longitude <= 180) {
		return model.DeviceIPLocation{}, nil
	}
	return loc, nil
}

func buildPanelWeather(ctx context.Context, q panelWeatherQuery, db internalHandlerDB, provider *service.WeatherForecastProvider) (panelWeatherReply, error) {
	reply := panelWeatherReply{V: 1, Action: "weather", SN: q.SN, RequestID: q.RequestID, Epoch: q.Epoch, Status: "error"}
	if !panelWeatherValid(q) {
		return reply, errors.New("invalid device location")
	}
	// Persist the city report even if the external weather provider is offline.
	location := panelWeatherLocation(q)
	if q.DeviceIP != "" {
		if err := savePanelLocation(ctx, db, q); err != nil {
			return reply, err
		}
	}
	if q.PreferStation {
		configured, err := configuredWeatherCity(ctx, db, q.SN)
		if err != nil {
			return reply, err
		}
		if configured.City != "" {
			location = configured
			reply.Source = "station"
		}
	}
	if location.City == "" {
		return reply, errors.New("no weather city available")
	}
	forecast, err := provider.Fetch(ctx, location.Latitude, location.Longitude, "auto", 7)
	if err != nil {
		return reply, err
	}
	reply.Status = "ok"
	reply.City = location.City
	reply.DeviceIP = q.DeviceIP
	reply.WeatherForecast = &forecast
	raw, err := json.Marshal(reply)
	if err != nil || len(raw) > 1800 {
		return panelWeatherReply{V: 1, Action: "weather", SN: q.SN, RequestID: q.RequestID, Epoch: q.Epoch, Status: "error"}, errors.New("weather response too large")
	}
	return reply, nil
}

// PanelWeather is internal-key authenticated by its router. The device bridge
// has already checked the MQTT topic SN against this query's SN. No server-IP
// fallback is performed, and no station/user location is overwritten.
func (h *InternalHandler) PanelWeather(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 768)
	var q panelWeatherQuery
	if c.ShouldBindJSON(&q) != nil || !panelWeatherValid(q) {
		response.Error(c, http.StatusBadRequest, "invalid device location")
		return
	}
	reply, _ := buildPanelWeather(c.Request.Context(), q, h.db, configuredPanelWeatherProvider())
	response.Success(c, reply)
}
func readDeviceIPLocation(ctx context.Context, db repository.DeviceIPLocationDB, sn string) (*model.DeviceIPLocation, error) {
	return service.NewDeviceLocationService(repository.NewDeviceIPLocationRepository(db)).Get(ctx, sn)
}

// IPLocation uses exactly the device-detail scope; IP-derived city is a separate
// estimate and cannot change the user's station address.
func (h *DeviceHandler) IPLocation(c *gin.Context) {
	sn := c.Param("sn")
	plan, admin, ok := overviewScope(c, h.db, "device")
	if !ok {
		return
	}
	allowed, err := h.deviceService.HasScopedAccess(c.Request.Context(), sn, plan, admin)
	if err != nil {
		response.InternalError(c, "authorization state unavailable")
		return
	}
	if !allowed {
		response.Error(c, http.StatusForbidden, "permission denied")
		return
	}
	if h.db == nil {
		response.InternalError(c, "location storage unavailable")
		return
	}
	location, err := readDeviceIPLocation(c.Request.Context(), h.db, sn)
	if err != nil {
		response.InternalError(c, "location storage unavailable")
		return
	}
	response.Success(c, location)
}
