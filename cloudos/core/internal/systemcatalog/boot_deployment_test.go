package systemcatalog

import (
	"errors"
	"os"
	"testing"
)

func TestBootDeploymentGuardSurvivesInterruptedInstall(t *testing.T) {
	catalog := separateCatalog(t)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: "base", RoleActive: "leaf", RoleBootConfig: "bcd"})
	sibling := enrollInstance(t, catalog, map[Role]string{RoleV0: "other"})
	failure := errors.New("power interrupted")
	err := catalog.WithBootDeployment(id, func(pool string, instance Instance, files map[Role]*os.File, protect func() error) error {
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	row, err := catalog.Inspect(id)
	if err != nil || !row.CanDelete {
		t.Fatalf("preflight failure prevented deletion: %+v %v", row, err)
	}
	for _, outcome := range []error{failure, nil} {
		err = catalog.WithBootDeployment(id, func(pool string, instance Instance, files map[Role]*os.File, protect func() error) error {
			if err := protect(); err != nil {
				return err
			}
			if files[RoleBootConfig] == nil || instance.InstanceID != id {
				t.Fatal("wrong target")
			}
			return outcome
		})
		if !errors.Is(err, outcome) {
			t.Fatal(err)
		}
		if err := catalog.Delete(id); !errors.Is(err, ErrReferenced) {
			t.Fatalf("orphaned boot entry: %v", err)
		}
	}
	if err := catalog.Delete(sibling); err != nil {
		t.Fatal(err)
	}
}
