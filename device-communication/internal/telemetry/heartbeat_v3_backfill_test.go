package telemetry

import (
	"testing"
	"time"
)

func TestHeartbeatV3OfflineBackfillTime(t *testing.T) {
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name              string
		age               time.Duration
		backfill, invalid bool
	}{
		{"live", time.Minute, false, false},
		{"five_minute_boundary", 5 * time.Minute, false, false},
		{"delayed", 5*time.Minute + time.Second, true, false},
		{"two_days", 48 * time.Hour, true, false},
		{"seven_days", 7 * 24 * time.Hour, true, false},
		{"eight_day_boundary", 8 * 24 * time.Hour, true, false},
		{"expired", 8*24*time.Hour + time.Second, false, true},
		{"future", -6 * time.Minute, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := now.Add(-tc.age).Unix()
			sample, err := ParseHeartbeatV3("PANEL", v3Envelope(v3RunSample, ts), now)
			if err != nil {
				t.Fatal(err)
			}
			if got := sample.QualityFlags&QualityBackfill != 0; got != tc.backfill {
				t.Fatalf("backfill=%v want %v", got, tc.backfill)
			}
			if got := sample.QualityFlags&QualityClockInvalid != 0; got != tc.invalid {
				t.Fatalf("invalid=%v want %v", got, tc.invalid)
			}
			want := ts
			if tc.invalid {
				want = now.Unix()
			}
			if sample.EventTime.Unix() != want {
				t.Fatalf("time=%v want %v", sample.EventTime.Unix(), want)
			}
			// Replayed content retains the same idempotency hash.
			again, err := ParseHeartbeatV3("PANEL", v3Envelope(v3RunSample, ts), now.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if sample.DataHash != again.DataHash {
				t.Fatal("replay changes data hash")
			}
		})
	}
}
