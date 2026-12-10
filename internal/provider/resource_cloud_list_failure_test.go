package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestComputeStackOnListFailure(t *testing.T) {
	cases := []struct {
		name   string
		prior  types.String
		isK8s  bool
		api    string
		want   string
		wantOK bool
	}{
		{"prior wins over API VM", types.StringValue("K8S"), false, "VM", "K8S", true},
		{"null prior, is_k8s", types.StringNull(), true, "VM", "K8S", true},
		{"unknown prior, is_k8s", types.StringUnknown(), true, "VM", "K8S", true},
		{"empty prior, is_k8s", types.StringValue(""), true, "VM", "K8S", true},
		{"null prior, not k8s", types.StringNull(), false, "VM", "VM", true},
		{"null prior, no API value", types.StringNull(), false, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := computeStackOnListFailure(CloudResult{IsK8s: tc.isK8s, ComputeStack: tc.api}, tc.prior)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("got (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
