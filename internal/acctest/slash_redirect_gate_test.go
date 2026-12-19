package acctest

import "testing"

// TestMain fails the package on a recorded slash redirect only for a real-API
// run. A mock-only run (credentials withheld, or none on the machine) must not
// be failed by a loopback mock that redirects after its tests passed.
func TestRealAPIRun(t *testing.T) {
	cases := []struct {
		name     string
		tfAcc    string
		token    string
		withheld string
		want     bool
	}{
		{name: "TF_ACC unset, credentials present", tfAcc: "", token: "test-token", want: false},
		{name: "TF_ACC set, credentials withheld", tfAcc: "1", token: "", withheld: "1", want: false},
		{name: "TF_ACC set, no credentials at all", tfAcc: "1", token: "", want: false},
		{name: "TF_ACC set, credentials resolve", tfAcc: "1", token: "test-token", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateCredentialResolutionEnv(t)
			t.Setenv("TF_ACC", tc.tfAcc)
			t.Setenv("ANYSCALE_CLI_TOKEN", tc.token)
			t.Setenv("ANYSCALE_TEST_CREDENTIALS_WITHHELD", tc.withheld)
			if got := realAPIRun(); got != tc.want {
				t.Errorf("realAPIRun() = %v, want %v", got, tc.want)
			}
		})
	}
}
