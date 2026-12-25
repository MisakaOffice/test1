package factorynative

import (
	"errors"
	"os"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func withReleasedWindowsVerifier(open func(func(profile, windowsDeploymentCheck) error) error, use func(profile, windowsDeploymentCheck) error) error {
	if open == nil || use == nil {
		return errors.New("Windows verification scope and callback are required")
	}
	var registered profile
	if err := open(func(current profile, _ windowsDeploymentCheck) error {
		registered = current
		return nil
	}); err != nil {
		return err
	}
	verify := func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		var entry string
		err := open(func(current profile, check windowsDeploymentCheck) error {
			if current != registered {
				return systemcatalog.ErrOwnership
			}
			if check == nil {
				return errors.New("Windows deployment verifier is required")
			}
			var err error
			entry, err = check(pool, instance, files)
			return err
		})
		if err != nil {
			return "", err
		}
		return entry, nil
	}
	return use(registered, verify)
}
