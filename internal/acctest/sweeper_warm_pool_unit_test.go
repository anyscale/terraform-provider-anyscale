package acctest

import (
	"testing"
	"time"
)

func TestWarmPoolSweepCandidates(t *testing.T) {
	cutoff := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	pools := []sweepWarmPoolResult{
		{ID: "wp_1", Name: "tfacc-wp-old", CreatedAt: "2026-12-10T08:00:00+00:00"},
		{ID: "wp_2", Name: "tfacc-wp-young", CreatedAt: "2026-12-10T13:00:00+00:00"},
		{ID: "wp_3", Name: "gpu-prod", CreatedAt: "2026-12-01T00:00:00+00:00"},
		{ID: "wp_4", Name: "tfacc-wp-badtime", CreatedAt: "yesterday"},
	}
	got := warmPoolSweepCandidates(pools, cutoff)
	if len(got) != 1 || got[0].ID != "wp_1" {
		t.Fatalf("candidates = %+v, want only wp_1 (sweepable prefix, old enough)", got)
	}
}
