package main

import (
	"context"
	"errors"
	"strings"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

type warmRequest struct {
	InstanceID string
	Mode       string
}

type prewarmTarget struct {
	InstanceID string
	Mode       string
}

type defaultPrewarmFuncs struct {
	reconcile func(context.Context) error
	inventory func(context.Context) (systemcatalog.Snapshot, error)
	warm      func(context.Context, prewarmTarget) error
}

func runDefaultPrewarm(ctx context.Context, funcs defaultPrewarmFuncs) error {
	if funcs.reconcile == nil || funcs.inventory == nil || funcs.warm == nil {
		return errors.New("default prewarm is incomplete")
	}
	if err := funcs.reconcile(ctx); err != nil {
		return err
	}
	snapshot, err := funcs.inventory(ctx)
	if err != nil {
		return err
	}
	target, ok := warmInventoryTarget(snapshot)
	if !ok {
		return nil
	}
	return funcs.warm(ctx, target)
}

func parseWarmRequest(data string) warmRequest {
	fields := strings.Fields(data)
	if len(fields) == 0 || len(fields) > 2 {
		return warmRequest{}
	}
	id := fields[0]
	if !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
		return warmRequest{}
	}
	request := warmRequest{InstanceID: id}
	if len(fields) == 2 {
		if fields[1] != "restore" && fields[1] != "persist" {
			return warmRequest{}
		}
		request.Mode = fields[1]
	}
	return request
}

func formatWarmRequest(request warmRequest) string {
	if request.InstanceID == "" {
		return ""
	}
	if request.Mode == "" {
		return request.InstanceID + "\n"
	}
	return request.InstanceID + " " + request.Mode + "\n"
}

func warmRequestMatchesTarget(request warmRequest, target prewarmTarget) bool {
	if request.InstanceID != target.InstanceID {
		return false
	}
	return request.Mode == "" || request.Mode == target.Mode
}

func warmTargetFromRequest(request warmRequest) (prewarmTarget, bool) {
	if request.InstanceID == "" || (request.Mode != "restore" && request.Mode != "persist") {
		return prewarmTarget{}, false
	}
	return prewarmTarget{InstanceID: request.InstanceID, Mode: request.Mode}, true
}

func warmInventoryTarget(snapshot systemcatalog.Snapshot) (prewarmTarget, bool) {
	if snapshot.PendingOperation != nil {
		return prewarmTarget{}, false
	}
	if snapshot.DefaultInstanceID != "" {
		for _, row := range snapshot.Systems {
			if row.InstanceID == snapshot.DefaultInstanceID && prewarmEligible(row) {
				mode := row.WindowsMode()
				if mode == "restore" || mode == "persist" {
					return prewarmTarget{InstanceID: row.InstanceID, Mode: mode}, true
				}
			}
		}
	}
	for _, row := range snapshot.Systems {
		if prewarmEligible(row) {
			mode := row.WindowsMode()
			if mode == "restore" || mode == "persist" {
				return prewarmTarget{InstanceID: row.InstanceID, Mode: mode}, true
			}
		}
	}
	return prewarmTarget{}, false
}

func prewarmEligible(row systemcatalog.System) bool {
	return row.Source == "" && strings.EqualFold(row.OSType, "windows") && !row.Busy &&
		row.Activity == "" && row.BootDeploymentReserved && row.BootState == "handoff-unverified" &&
		row.DataDiskID == ""
}
