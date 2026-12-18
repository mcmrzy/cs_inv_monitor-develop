package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"inv-api-server/internal/middleware"
	"inv-api-server/internal/model"
)

func linkState(raw any) string {
	switch raw {
	case true, 1, float64(1), "1", "online":
		return "online"
	case false, 0, float64(0), "0", "offline":
		return "offline"
	}
	return "unknown"
}

func diagnose(rt map[string]any, device *model.Device, now time.Time) map[string]any {
	info, _ := rt["info"].(map[string]any)
	sys, _ := rt["sys"].(map[string]any)
	infoData, _ := info["data"].(map[string]any)
	sysData, _ := sys["data"].(map[string]any)
	value := func(names ...string) any {
		for _, src := range []map[string]any{rt, sysData, sys, infoData, info} {
			for _, n := range names {
				if src[n] != nil {
					return src[n]
				}
			}
		}
		return nil
	}
	board := linkState(rt["online"])
	stamp, _ := rt["updated_at"].(string)
	sample, _ := time.Parse(time.RFC3339Nano, stamp)
	summary, _ := rt["bms_summary"].(map[string]any)
	out := map[string]any{"mac": value("mac", "mac_address", "wifi_mac"), "wifi_rssi": value("wifi_rssi", "rssi"), "mqtt_connected": value("mqtt_connected"), "reset_reason": value("reset_reason", "reboot_reason"), "uptime_sec": value("uptime_sec", "uptime_s", "uptime")}
	if device != nil {
		if board == "unknown" {
			board = linkState(device.Status == 1 || device.Status == 2)
		}
		if sample.IsZero() && device.TelemetryUpdatedAt != nil {
			sample = *device.TelemetryUpdatedAt
		}
		if summary == nil {
			summary = device.BMSSummary
		}
		reported := device.ReportedModel
		if reported == "" {
			reported, _ = infoData["model"].(string)
			if reported == "" {
				reported, _ = info["model"].(string)
			}
		}
		reported = strings.TrimSpace(reported)
		out["reported_model"] = reported
		if device.ModelID > 0 && reported != "" && !strings.EqualFold(reported, "CS-MB-PANEL") && device.BoundModel != "" {
			canonical := func(v string) string {
				v = strings.ToUpper(strings.TrimSpace(v))
				if v == "PWR2KH12H1" {
					return "2KU"
				}
				return v
			}
			out["model_match"] = canonical(reported) == canonical(device.BoundModel)
		}
	}
	if !sample.IsZero() {
		out["sample_time"] = sample.UTC()
	}
	inv, bms, state := "unknown", "unknown", "unknown"
	fresh := !sample.IsZero() && !sample.After(now.Add(time.Minute)) && now.Sub(sample) <= 5*time.Minute
	if board == "offline" {
		state = "offline"
	} else if board == "online" {
		if fresh {
			inv = linkState(value("inverter_online", "dsp_online", "modbus_online", "uart_online"))
			if inv == "unknown" && (value("work_state", "run_mode", "ac_output_voltage", "ac_power", "pv_total_power", "output_power") != nil || rt["ac"] != nil) {
				inv = "online"
			}
			bms = linkState(value("bms_online"))
		} else if !sample.IsZero() {
			inv = "stale"
		}
		if summary != nil {
			expires, _ := summary["expires_at"].(string)
			until, err := time.Parse(time.RFC3339Nano, expires)
			if err != nil || !until.After(now) || until.After(now.Add(215*time.Second)) {
				bms = "stale"
			} else {
				bms = linkState(summary["bms_online"])
			}
		}
		switch {
		case inv == "offline":
			state = "inverter_fault"
		case inv == "stale":
			state = "stale"
		case bms == "offline":
			state = "bms_fault"
		case bms == "stale":
			state = "stale"
		case inv == "online" && bms == "online":
			state = "normal"
		}
	}
	out["board"], out["inverter"], out["bms"], out["state"] = board, inv, bms, state
	return out
}

type serviceMilestone struct {
	Event   string `json:"event_type"`
	Created string `json:"created_at"`
	Detail  string `json:"detail"`
}

// The normal detail endpoint stays local. Only an explicit service view can contact the factory.
func (h *DeviceHandler) addServiceHistory(c *gin.Context, sn string, out map[string]any) {
	ctx := c.Request.Context()
	rows, err := h.db.Query(ctx, `SELECT status,firmware_version,created_at FROM device_upgrades WHERE device_sn=$1 ORDER BY created_at DESC,id DESC LIMIT 10`, sn)
	if err == nil {
		upgrades := []gin.H{}
		for rows.Next() {
			var status, version string
			var at time.Time
			if rows.Scan(&status, &version, &at) == nil {
				upgrades = append(upgrades, gin.H{"status": status, "version": version, "created_at": at})
			}
		}
		rows.Close()
		if rows.Err() == nil {
			out["upgrades"] = upgrades
		}
	}
	if !middleware.GetIsSystemAdmin(c) {
		return
	}
	timeline := []serviceMilestone{}
	rows, err = h.db.Query(ctx, `SELECT status,created_at,updated_at FROM work_orders WHERE device_sn=$1 ORDER BY updated_at DESC LIMIT 20`, sn)
	if err == nil {
		for rows.Next() {
			var status string
			var created, updated time.Time
			if rows.Scan(&status, &created, &updated) == nil {
				timeline = append(timeline, serviceMilestone{"work_order", created.Format(time.RFC3339), "open"})
				if status != "open" {
					timeline = append(timeline, serviceMilestone{"work_order", updated.Format(time.RFC3339), status})
				}
			}
		}
		rows.Close()
	}
	defer func() { out["timeline"] = timeline }()
	token := os.Getenv("FACTORY_CATALOG_TOKEN")
	base, err := url.Parse(os.Getenv("FACTORY_CATALOG_URL"))
	out["factory_available"] = false
	if err != nil || base.Host == "" || base.User != nil || (base.Scheme != "http" && base.Scheme != "https") || token == "" {
		return
	}
	target := base.JoinPath("api/catalog/bridge-device")
	target.RawQuery = url.Values{"sn": {sn}}.Encode()
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", target.String(), nil)
	if err != nil {
		return
	}
	req.Header.Set(factoryCatalogHeader, token)
	res, err := factoryCatalogClient.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	var record struct {
		SN, MAC  string
		Timeline []serviceMilestone
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&record) != nil || record.SN != sn {
		return
	}
	out["factory_available"] = true
	out["factory_mac"] = record.MAC
	if out["mac"] == nil {
		out["mac"] = record.MAC
	}
	timeline = append(timeline, record.Timeline...)
}
