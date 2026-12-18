package repository

import "testing"

func TestDeviceIssues(t *testing.T) {
	for _, key := range []string{"no_data", "long_offline", "model", "firmware", "ota_failed", "flapping"} {
		if DeviceIssueClause(key) == "" {
			t.Error(key)
		}
	}
	if DeviceIssueClause("other") != "" {
		t.Fatal("unrecognized filter")
	}
}
