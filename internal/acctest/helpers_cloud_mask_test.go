package acctest

import (
	"bytes"
	"testing"
)

func TestMaskCloudIDInCI(t *testing.T) {
	var out bytes.Buffer
	t.Setenv("GITHUB_ACTIONS", "")
	maskCloudIDInCI(&out, "cld_masktest_off")
	if out.Len() != 0 {
		t.Fatalf("must print nothing outside GitHub Actions, got %q", out.String())
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	maskCloudIDInCI(&out, "cld_masktest_on")
	maskCloudIDInCI(&out, "cld_masktest_on")
	maskCloudIDInCI(&out, "")
	if got, want := out.String(), "::add-mask::cld_masktest_on\n"; got != want {
		t.Fatalf("got %q, want exactly one %q", got, want)
	}
}
