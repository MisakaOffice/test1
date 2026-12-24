package systemcatalog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WithBootFiles lends the registered read-only boot files to use while the
// catalog and its separate pool are read-locked. The handles expire on return.
func (catalog Catalog) WithBootFiles(id string, use func(poolID string, instance Instance, files map[Role]*os.File) error) error {
	if use == nil {
		return errors.New("boot file callback is required")
	}
	return catalog.withBootFiles(id, false, "", func(poolID string, instance Instance, files map[Role]*os.File, _ func() error) error {
		return use(poolID, instance, files)
	})
}

func (catalog Catalog) WithBootDeployment(id string, use func(string, Instance, map[Role]*os.File, func() error) error) error {
	return catalog.withBootFiles(id, true, "", use)
}

func (catalog Catalog) SelectWindowsMode(id, mode string, verify func(string, Instance, map[Role]*os.File) error) error {
	if verify == nil || mode != "restore" && mode != "persist" {
		return errors.New("invalid Windows mode selection")
	}
	return catalog.withBootFiles(id, false, mode, func(pool string, instance Instance, files map[Role]*os.File, _ func() error) error {
		return verify(pool, instance, files)
	})
}

func (catalog Catalog) withBootFiles(id string, reserve bool, mode string, use func(string, Instance, map[Role]*os.File, func() error) error) error {
	if !validHex(id, 16) {
		return ErrNotFound
	}
	if use == nil {
		return errors.New("boot file callback is required")
	}
	called := false
	err := catalog.withStore(reserve || mode != "", false, func(store *store, state *state) error {
		if state.PoolID == "" {
			return fmt.Errorf("%w: boot files require a registered separate pool", ErrOwnership)
		}
		if err := state.requireIdle(); err != nil {
			return err
		}
		instance, ok := state.Instances[id]
		if !ok {
			return ErrNotFound
		}
		if len(state.Activities) != 0 {
			return ErrBusy
		}
		if mode != "" && !bootReturnEligible(instance) {
			return ErrOwnership
		}
		directory := store.instanceDir(id)
		if err := store.checkArtifacts(directory, instance, checkLayout); err != nil {
			return err
		}
		files := make(map[Role]*os.File)
		for _, artifact := range instance.Artifacts {
			switch artifact.Role {
			case RoleV0, RoleV1, RoleActive, RoleBootConfig:
			default:
				continue
			}
			file, info, err := store.openRegular(filepath.Join(directory, artifact.Name), os.O_RDONLY)
			if err != nil {
				return fmt.Errorf("%w: open %s: %v", ErrOwnership, artifact.Role, err)
			}
			defer file.Close()
			if err := artifact.checkHandle(file, info); err != nil {
				return err
			}
			files[artifact.Role] = file
		}
		called = true
		var protect func() error
		if reserve {
			protect = func() error {
				if state.Instances[id].BootDeploymentReserved {
					return nil
				}
				protected := state.Instances[id]
				protected.BootDeploymentReserved = true
				state.Instances[id] = protected
				if err := store.save(state); err != nil {
					state.Instances[id] = instance
					return err
				}
				return nil
			}
		}
		if err := use(state.PoolID, instance, files, protect); err != nil || mode == "" || mode == instance.WindowsMode() {
			return err
		}
		if err := store.checkArtifacts(directory, instance, checkLayout); err != nil {
			return err
		}
		instance.DefaultMode = mode
		state.Instances[id] = instance
		return store.save(state)
	})
	if err == nil && !called {
		return ErrNotFound
	}
	return err
}
