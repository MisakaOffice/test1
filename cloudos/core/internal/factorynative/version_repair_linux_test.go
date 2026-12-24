package factorynative

import "testing"

func TestRepairVerbIsNotACatalogAction(t *testing.T) {
	if action, boots := versionAction("baseline-repair"); action != "" || boots {
		t.Fatalf("baseline-repair must not map to a catalog action: %q %v", action, boots)
	}
}
