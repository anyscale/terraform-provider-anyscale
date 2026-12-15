package acctest

import (
	"bytes"
	"strings"
	"testing"
)

// The confirmation line is printed in public CI logs, so it must not carry the
// fixture cloud's ID; the ID goes only to the mask command.
func TestLogSweepOrgConfirmed_LineCarriesNoCloudID(t *testing.T) {
	const id = "cld_orgguardtest_secret"
	forgetMasked(t, id)
	t.Setenv("GITHUB_ACTIONS", "true")

	var maskOut, logOut bytes.Buffer
	logSweepOrgConfirmed(&maskOut, &logOut, defaultKnownGoodCloudName, id)

	if strings.Contains(logOut.String(), "cld_") || strings.Contains(logOut.String(), id) {
		t.Fatalf("log line carries a cloud ID: %q", logOut.String())
	}
	if !strings.Contains(logOut.String(), defaultKnownGoodCloudName) {
		t.Fatalf("log line should name the fixture cloud, got %q", logOut.String())
	}
	if got, want := maskOut.String(), "::add-mask::"+id+"\n"; got != want {
		t.Fatalf("the ID must be masked in CI: got %q, want %q", got, want)
	}
}
