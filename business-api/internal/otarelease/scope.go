package otarelease

import "slices"

// UnifiedScope is a firmware scope only. It is never a device identity.
// Single-model releases, including historical unified images, stay single-model.
const UnifiedScope = "KU-MODBUS-UNIFIED"

func UnifiedPanel(target, version string) bool {
	return target == "esp" && len(version) <= 31 && unified.MatchString(version)
}

// PWR2KH12H1 is the registered code for 2KU. Older devices may use its display name.
func PanelModels() []string {
	return []string{"PWR2KH12H1", "2KU", "3KU", "6KU", "12KU"}
}

func DeviceModels(scope, target string) []string {
	if scope != UnifiedScope {
		return []string{scope}
	}
	if target != "esp" {
		return []string{}
	}
	return PanelModels()
}

func MatchesDevice(scope, target, version, device string) bool {
	if scope != UnifiedScope {
		return scope == device
	}
	return UnifiedPanel(target, version) && slices.Contains(PanelModels(), device)
}

// Shared and individual releases must respect each other's anti-rollback counters.
func OverlappingScopes(scope, target string) []string {
	if target == "esp" {
		if scope == UnifiedScope {
			return append(PanelModels(), UnifiedScope)
		}
		if slices.Contains(PanelModels(), scope) {
			return []string{scope, UnifiedScope}
		}
	}
	return []string{scope}
}
