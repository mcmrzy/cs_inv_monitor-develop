package repository

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestPanelBatteryExpiry(t *testing.T) {
	now := time.Now()
	s := map[string]any{"layout": 1.0, "bms_online": 1.0, "vendor_warning": 1, "charge_allowed": true, "charge_limit_a": 50.0, "cell_voltages": make([]any, 32), "expires_at": now.Add(time.Second).UTC().Format(time.RFC3339Nano)}
	markBMSSummaryFreshness(s, now)
	require.Len(t, s["cell_voltages"], 32)
	markBMSSummaryFreshness(s, now.Add(2*time.Second))
	require.Empty(t, s["cell_voltages"])
	require.Nil(t, s["charge_allowed"])
	require.Nil(t, s["vendor_warning"])
	require.Nil(t, s["charge_limit_a"])
	require.Contains(t, bmsHistoryProjectionSQL(), "IN ('0','1')")
}
