package factorynative

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func withWindowsBootFiles(ctx context.Context, catalog systemcatalog.Catalog, id string, verify windowsDeploymentCheck, use func(string, systemcatalog.Instance, map[systemcatalog.Role]*os.File) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if verify == nil || use == nil {
		return errors.New("Windows boot verification and callback are required")
	}
	attempt := func() (bool, error) {
		called := false
		err := catalog.WithBootFiles(id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
			called = true
			if _, err := verify(pool, instance, files); err != nil {
				return err
			}
			return use(pool, instance, files)
		})
		return called, err
	}
	called, err := attempt()
	if err == nil || called || !errors.Is(err, systemcatalog.ErrOwnership) {
		return err
	}
	row, inspectErr := catalog.Inspect(id)
	if inspectErr != nil {
		return errors.Join(err, inspectErr)
	}
	slot := strings.ToUpper(row.DefaultSlot)
	if slot == "" {
		slot = "V0"
	}
	if reconcileErr := catalog.ReconcileExternalWindowsReturn(id, "persist", func(reader io.ReaderAt) error {
		_, chainErr := verifyWindowsReturnChain(reader, id, slot, true)
		return chainErr
	}, nil); reconcileErr != nil {
		return errors.Join(err, reconcileErr)
	}
	_, err = attempt()
	return err
}
