package otarelease

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnifiedPanelScope(t *testing.T) {
	const version = "0.6.73-modbus-unified"
	for _, device := range []string{"PWR2KH12H1", "2KU", "3KU", "6KU", "12KU"} {
		require.True(t, MatchesDevice(UnifiedScope, "esp", version, device))
		require.Contains(t, OverlappingScopes(device, "esp"), UnifiedScope)
		require.Contains(t, OverlappingScopes(UnifiedScope, "esp"), device)
	}
	for _, device := range []string{"L10", "CS-MB-PANEL", "", UnifiedScope, "8KU"} {
		require.False(t, MatchesDevice(UnifiedScope, "esp", version, device))
	}
	for _, target := range []string{"arm", "dsp", "bms"} {
		require.False(t, MatchesDevice(UnifiedScope, target, version, "6KU"))
		require.Empty(t, DeviceModels(UnifiedScope, target))
	}
	require.False(t, MatchesDevice("3KU", "esp", version, "6KU"))
	require.False(t, MatchesDevice(UnifiedScope, "esp", "0.6.21-modbus-full", "6KU"))
	require.False(t, MatchesDevice(UnifiedScope, "esp", "1.2.3", "6KU"))
}
