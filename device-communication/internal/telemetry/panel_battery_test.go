package telemetry

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Fixtures are emitted by esp32_modbus_panel/tests/csergy_bms_test.py.
func TestPanelPylonModuleCells(t *testing.T) {
	data, err := os.ReadFile("testdata/panel-bms-3-cells.json")
	require.NoError(t, err)
	var e BatterySummaryEnvelope
	require.NoError(t, json.Unmarshal(data, &e))
	s, err := DecodeBatterySummary(&e, time.Now())
	require.NoError(t, err)
	require.Equal(t, "PYLON", s["protocol"])
	require.Equal(t, 11.859, s["voltage"], "module voltage must not overwrite the system reading")
	cells := s["cell_voltages"].([]*float64)
	require.Len(t, cells, 15)
	require.Equal(t, 3397.0, *cells[0])
	require.Equal(t, 3402.0, *cells[14])
}

func TestJBDDemandAndTelemetry(t *testing.T) {
	data, err := os.ReadFile("testdata/panel-bms-2-demand.json")
	require.NoError(t, err)
	var e BatterySummaryEnvelope
	require.NoError(t, json.Unmarshal(data, &e))
	s, err := DecodeBatterySummary(&e, time.Now())
	require.NoError(t, err)
	require.Equal(t, "JBD A14", s["protocol"])
	require.Equal(t, uint16(287), s["cycle_count"])
	cells := s["cell_voltages"].([]*float64)
	require.Len(t, cells, 16)
	require.Equal(t, 3300.0, *cells[0])
	require.Equal(t, 3308.0, *cells[15])
	require.Equal(t, uint16(10), s["cell_delta_mv"])
	require.Equal(t, -3.0, s["min_cell_temp"])
	require.Equal(t, 25.5, s["max_cell_temp"])
	require.Equal(t, 56.4, s["charge_limit_v"])
	require.Equal(t, 44.0, s["discharge_limit_v"])
	require.Equal(t, 40.1, s["charge_limit_a"])
	require.Equal(t, 60.0, s["discharge_limit_a"])
	require.Equal(t, true, s["charge_allowed"])
	require.Equal(t, true, s["discharge_allowed"])
	e.Bytes[34], e.Bytes[35] = json.RawMessage("255"), json.RawMessage("255")
	s, err = DecodeBatterySummary(&e, time.Now())
	require.NoError(t, err)
	require.Nil(t, s["cycle_count"])
}

func TestPanelFirmwareSummaries(t *testing.T) {
	now := time.Unix(1791400000, 0).UTC()
	for i, protocol := range []string{"CSERGY", "JBD A14", "PYLON"} {
		data, err := os.ReadFile(fmt.Sprintf("testdata/panel-bms-%d.json", i+1))
		require.NoError(t, err)
		var e BatterySummaryEnvelope
		require.NoError(t, json.Unmarshal(data, &e))
		var env map[string]any
		require.NoError(t, json.Unmarshal(v3Envelope(v3RunSample, now.Unix()), &env))
		env["data"].(map[string]any)["bms_summary"] = &e
		payload, err := json.Marshal(env)
		require.NoError(t, err)
		sample, err := ParseHeartbeatV3("PANEL", payload, now)
		require.NoError(t, err)
		s := sample.BMSSummary
		require.Equal(t, protocol, s["protocol"])
		require.Equal(t, 49.0, *sample.Battery.Voltage)
		require.Equal(t, []float64{700, 52.9, 11.859}[i], s["voltage"])
		require.Equal(t, []float64{-12.5, 12.34, 25}[i], s["current"])
		require.Equal(t, []float64{65.2, 87, 98}[i], s["soc"])
		require.Nil(t, s["warning_flag"])
		require.Nil(t, s["battery_count"], "cell slots do not indicate the number of packs")
		cells := s["cell_voltages"].([]*float64)
		switch i {
		case 0:
			require.Len(t, cells, 32)
			require.Nil(t, cells[1])
			require.Equal(t, 3400.0, *cells[31])
			require.Equal(t, 40.1, s["charge_limit_a"])
			require.Equal(t, -3.0, s["min_cell_temp"])
		case 1:
			require.Len(t, cells, 2)
			require.Equal(t, uint16(32), s["vendor_warning"])
			require.Nil(t, s["charge_limit_a"])
			require.Nil(t, s["cycle_count"])
		case 2:
			require.Empty(t, cells)
			require.Equal(t, uint16(253), s["cell_delta_mv"])
			require.Equal(t, false, s["discharge_allowed"])
			require.Equal(t, 26.8, s["max_cell_temp"])
		}
		env["t"] = now.Add(-time.Hour).Unix()
		payload, err = json.Marshal(env)
		require.NoError(t, err)
		old, err := ParseHeartbeatV3("PANEL", payload, now)
		require.NoError(t, err)
		require.Equal(t, now.Add(-time.Hour+210*time.Second).Format(time.RFC3339Nano), old.BMSSummary["expires_at"])
		*e.AgeMS = 5000
		s, err = DecodeBatterySummary(&e, now)
		require.NoError(t, err)
		require.Equal(t, 0, s["bms_online"])
		require.Nil(t, s["voltage"])
		require.Nil(t, s["cell_voltages"])
		e.Bytes[0] = json.RawMessage("4")
		_, err = DecodeBatterySummary(&e, now)
		require.Error(t, err)
	}
}
