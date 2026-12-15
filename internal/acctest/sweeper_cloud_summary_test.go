package acctest

import (
	"testing"
	"time"
)

func TestCloudSweepTally(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	minAge := 2 * time.Hour
	clouds := []sweepableCloudResult{
		{ID: "cld_1", Name: "tfacc-cloud-old", CreatedAt: "2026-12-10T08:00:00Z"},
		{ID: "cld_2", Name: "tfacc-cloud-young", CreatedAt: "2026-12-10T11:30:00Z"},
		{ID: "cld_3", Name: "tf-test-bad-time", CreatedAt: "yesterday"},
		{ID: "cld_4", Name: defaultKnownGoodCloudName, CreatedAt: "2026-01-01T00:00:00Z"},
		{ID: "cld_5", Name: "aws-prod-east", CreatedAt: "2025-01-01T00:00:00Z"},
		{ID: "cld_6", Name: "aws-staging", CreatedAt: "2025-01-01T00:00:00Z"},
		{ID: "cld_7", Name: "gcp-demo", CreatedAt: "2025-01-01T00:00:00Z"},
		{ID: "cld_8", Name: "nodash", CreatedAt: "2025-01-01T00:00:00Z"},
	}
	var tally cloudSweepTally
	var candidates []string
	for _, c := range clouds {
		verdict, _, _ := classifyCloudForSweep(c, now, minAge)
		tally.record(c, verdict)
		if verdict == cloudCandidate {
			candidates = append(candidates, c.ID)
		}
	}
	// Only the old prefixed cloud is a candidate: nothing is deleted that was
	// not already deleted.
	if len(candidates) != 1 || candidates[0] != "cld_1" {
		t.Fatalf("candidates = %v, want [cld_1]", candidates)
	}
	tally.deleted = 1
	want := "listed 8, prefix-matched 3, kept-young 2, kept-protected 1, deleted 1, failed 0"
	if got := tally.summary(); got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
	if got, want := tally.unmatchedSummary(), "(none)=1, aws=2, gcp=1"; got != want {
		t.Errorf("unmatched = %q, want %q", got, want)
	}
}

func TestCloudSweepTally_NoUnmatchedIsSilent(t *testing.T) {
	var tally cloudSweepTally
	tally.record(sweepableCloudResult{Name: "tfacc-x"}, cloudCandidate)
	if got := tally.unmatchedSummary(); got != "" {
		t.Errorf("unmatched = %q, want empty", got)
	}
}
