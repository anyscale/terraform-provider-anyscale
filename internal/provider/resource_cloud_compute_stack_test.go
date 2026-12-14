package provider

import "testing"

func TestReadComputeStack(t *testing.T) {
	vm := CloudDeploymentResult{ComputeStack: "VM"}
	k8s := CloudDeploymentResult{ComputeStack: "K8S"}
	cases := []struct {
		name      string
		cloud     CloudResult
		resources []CloudDeploymentResult
		primary   *CloudDeploymentResult
		want      string
		wantOK    bool
	}{
		// The API reports compute_stack VM for a cloud with no resources;
		// is_k8s is the only record of what the cloud was created as.
		{"empty cloud, is_k8s true", CloudResult{ComputeStack: "VM", IsK8s: true}, nil, nil, "K8S", true},
		{"empty cloud, is_k8s false", CloudResult{ComputeStack: "VM"}, nil, nil, "VM", true},
		// A primary resource wins over the flag, as before.
		{"primary VM, is_k8s true", CloudResult{ComputeStack: "VM", IsK8s: true}, []CloudDeploymentResult{vm}, &vm, "VM", true},
		{"primary K8S, is_k8s false", CloudResult{ComputeStack: "VM"}, []CloudDeploymentResult{k8s}, &k8s, "K8S", true},
		// Resources but no usable primary: the derived value, unchanged.
		{"no primary, derived K8S", CloudResult{ComputeStack: "K8S", IsK8s: true}, []CloudDeploymentResult{{}, {}}, nil, "K8S", true},
		{"no primary, nothing derived", CloudResult{}, []CloudDeploymentResult{{}, {}}, nil, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := readComputeStack(tc.cloud, tc.resources, tc.primary)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("readComputeStack = %q, %v; want %q, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
