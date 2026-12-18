package service

import (
	"fmt"
	"testing"
)

func TestAppRolloutThreshold(t *testing.T) {
	for _, id := range []string{"", "small", "not valid user id", "123456789012345!"} {
		if appRolloutThreshold(id) != 100 {
			t.Fatal("invalid identifier should only see stable versions")
		}
	}
	hits := 0
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("sample-installation-%04d", i)
		threshold := appRolloutThreshold(id)
		if threshold < 1 || threshold > 100 || threshold != appRolloutThreshold(id) {
			t.Fatal("unstable cohort", id, threshold)
		}
		if threshold <= 10 {
			hits++
		}
	}
	if hits < 60 || hits > 140 {
		t.Fatalf("unexpected cohort size %d", hits)
	}
	if len(SelectByRollout([]int64{1, 2}, 1, 0)) != 0 {
		t.Fatal("paused rollout includes recipients")
	}
}
