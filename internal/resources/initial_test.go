package resources_test

import (
	"testing"

	"claudam/internal/resources"
)

func TestInitialHostConfigValid(t *testing.T) {
	for _, n := range []int{1, 7, 99} {
		s := resources.InitialHostConfig("metal-x", n, "vmbr0", "203.0.113.5")
		if err := resources.ValidateHostConfig("metal-x", &s); err != nil {
			t.Fatalf("host %d: %v", n, err)
		}
		b, err := resources.Canonicalize(s)
		if err != nil || !resources.IsCanonical(b) {
			t.Fatalf("canonical: %v", err)
		}
		if len(s.Storage.DataDisks) != 0 {
			t.Fatal("data disks chosen automatically")
		}
	}
}
