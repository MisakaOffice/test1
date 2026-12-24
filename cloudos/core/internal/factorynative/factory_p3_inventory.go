package factorynative

import (
	"errors"
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func mergeFactoryP3Inventory(snapshot systemcatalog.Snapshot, rows []systemcatalog.System, err error) (systemcatalog.Snapshot, error) {
	if errors.Is(err, os.ErrNotExist) {
		return snapshot, nil
	}
	if err != nil {
		return systemcatalog.Snapshot{}, fmt.Errorf("不能核对 P3 Linux 库存：%w", err)
	}
	snapshot.Systems = append(snapshot.Systems, rows...)
	return snapshot, nil
}
