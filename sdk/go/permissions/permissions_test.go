package permissions

import (
	"slices"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
)

// The constants are exactly the permissions the contracts declare.
func TestContract(t *testing.T) {
	var want []string
	for _, p := range spec.ContractPermissions() {
		want = append(want, p.Name)
	}
	got := slices.Sorted(slices.Values(Contract))
	if !slices.Equal(got, want) {
		t.Errorf("constants %v, contracts declare %v", got, want)
	}
}
