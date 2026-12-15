package acctest

import (
	"errors"
	"testing"
)

// The accelerator-set real-API tests skip only when the org flag is off. This pins which errors
// count as that refusal, so a real regression in the resource fails instead of skipping.
func TestAcceleratorSetsRefusalMatcher(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "real refusal, wrapped across lines as Terraform prints it",
			err: errors.New("Error: API Request Failed\n\n  with anyscale_compute_config.test,\n\n" +
				"Failed to create compute config (HTTP 422): Node 'head' sets the accelerator\n" +
				"set 'in(A10G,L4)' in required label ray.io/accelerator-type, and accelerator\n" +
				"sets are not enabled for this organization yet. Name one accelerator."),
			want: true,
		},
		{
			name: "refusal on one line",
			err:  errors.New("Failed to create compute config (HTTP 422): accelerator sets are not enabled for this organization yet."),
			want: true,
		},
		{
			name: "other 422 that mentions accelerator",
			err:  errors.New("Failed to create compute config (HTTP 422): unknown accelerator type 'ZZ9'"),
			want: false,
		},
		{
			name: "server error that mentions accelerator and in(",
			err:  errors.New("Failed to create compute config (HTTP 500): accelerator in(A10G,L4) crashed the scheduler"),
			want: false,
		},
		{
			name: "plan diff mentioning declarative accelerator sets",
			err:  errors.New("After applying this test step, the plan was not empty: accelerator-type in(L4,A10G) => in(A10G,L4)"),
			want: false,
		},
		{
			name: "not enabled but not a 422",
			err:  errors.New("HTTP 403: not enabled for this organization"),
			want: false,
		},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isAcceleratorSetsRefusal(tc.err); got != tc.want {
				t.Errorf("isAcceleratorSetsRefusal = %v, want %v", got, tc.want)
			}
		})
	}
}
