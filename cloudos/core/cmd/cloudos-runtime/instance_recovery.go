package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

var recoveryInstanceID = regexp.MustCompile(`^[a-f0-9]{32}$`)

func recoverInstancePool(ctx context.Context, args map[string]json.RawMessage, withPool func(context.Context, bool, *imagebundle.Manifest, func(systemcatalog.Catalog, factorynative.InstancePreparation, string) error) error) (systemcatalog.Snapshot, error) {
	var view systemcatalog.Snapshot
	kind, kindErr := maintenanceText(args, "kind")
	id, idErr := maintenanceText(args, "instanceId")
	if len(args) != 2 || kindErr != nil || idErr != nil || (kind != "enroll" && kind != "delete" && kind != "win-save" && kind != "win-discard") || !recoveryInstanceID.MatchString(id) {
		return view, errors.New("恢复请求没有指定有效的未决事务")
	}
	err := withPool(ctx, true, nil, func(catalog systemcatalog.Catalog, _ factorynative.InstancePreparation, _ string) error {
		if err := catalog.RecoverPending(systemcatalog.Operation{Kind: kind, InstanceID: id}); err != nil {
			return err
		}
		var err error
		view, err = catalog.List()
		return err
	})
	return view, err
}
