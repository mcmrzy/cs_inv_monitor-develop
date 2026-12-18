package service

import (
	"inv-api-server/internal/repository"
	"testing"
	"time"
)

func TestNextScheduledActionMatchesPersistedTimer(t *testing.T) {
	at := time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC)
	rev := int64(2)
	plan := repository.EnergySchedule{Enabled: true, Timezone: "Asia/Shanghai", NextDueAt: &at, BindingRevision: &rev, ArmedActions: []string{energyCharge}, Periods: []map[string]any{
		{"id": "night", "action": "ac_charge", "days": []int{1}, "start": "23:30", "end": "02:00", "target_soc_pct": 80},
	}}
	caps := []EnergyActionCapability{{Action: energyCharge, Available: true}}
	if got := nextScheduledAction(&plan, caps); got == nil || !got.Armed || got.Action != energyCharge || !got.At.Equal(at) {
		t.Fatal(got)
	}
	if got := nextScheduledAction(&plan, nil); got == nil || got.Armed {
		t.Fatal("lost capability", got)
	}
	plan.ArmedActions = nil
	if got := nextScheduledAction(&plan, caps); got == nil || got.Armed {
		t.Fatal("draft became executable", got)
	}
	plan.Enabled = false
	if nextScheduledAction(&plan, caps) != nil {
		t.Fatal("disabled timer")
	}
	plan.Enabled = true
	at = at.Add(time.Minute)
	if nextScheduledAction(&plan, caps) != nil {
		t.Fatal("incorrect timer matched")
	}
}
