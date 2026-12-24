package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
)

type Result struct {
	SchemaVersion  int    `json:"schemaVersion"`
	SystemID       string `json:"systemId"`
	Name           string `json:"name"`
	Mode           string `json:"mode"`
	Verification   string `json:"verification"`
	WindowsBoot    string `json:"windowsBoot"`
	BootNext       string `json:"bootNext,omitempty"`
	CacheBusy      bool   `json:"cacheBusy"`
	Recovery       string `json:"recovery,omitempty"`
	SealGeneration string `json:"sealGeneration,omitempty"`
}

type identity struct {
	disk        diskTarget
	firmware    bootState
	windowsBoot uint16
	next        *uint16
	cacheBusy   bool
	standalone  bool
}

type diskTarget struct {
	path      string
	sector    uint64
	table     gpt
	parts     [4]blockPartition
	installed bool
}

type blockPartition struct {
	path, dev, sys string
}

type inspection struct {
	files          [3]os.FileInfo
	flags          uint16
	seal           sealRecord
	sealGeneration string
}

type actions struct {
	identify   func(context.Context) (identity, error)
	inspectESP func(context.Context, identity) error
	inspect    func(context.Context, identity, bool) (inspection, error)
	replace    func(context.Context, identity, inspection) (string, error)
	schedule   func(context.Context, identity) error
	seal       func(context.Context, identity) (string, error)
	statusSeal func(identity) error
}

func ValidVerb(mode string) bool {
	return mode == "status" || mode == "keep" || mode == "restore" || mode == "seal"
}

func runWorkflow(ctx context.Context, mode string, registered profile, ops actions) (Result, error) {
	if !ValidVerb(mode) {
		return Result{}, errors.New("expected one of status, keep, restore, seal")
	}
	state, err := ops.identify(ctx)
	if err != nil {
		return Result{}, err
	}
	result := Result{SchemaVersion: 1, SystemID: registered.systemID, Name: registered.name, Mode: mode,
		Verification: "identity", WindowsBoot: fmt.Sprintf("%04X", state.windowsBoot), CacheBusy: state.cacheBusy}
	if state.next != nil {
		result.BootNext = fmt.Sprintf("%04X", *state.next)
	}
	if mode == "status" {
		if err := ops.statusSeal(state); err != nil {
			return Result{}, err
		}
		return result, nil
	}
	if state.next != nil || state.cacheBusy {
		return Result{}, errors.New("existing BootNext or WINCACHE in use; no factory operation performed")
	}
	if err := ops.inspectESP(ctx, state); err != nil {
		return Result{}, fmt.Errorf("ESP verification: %w", err)
	}
	if mode == "seal" {
		generation, err := ops.seal(ctx, state)
		if err != nil {
			return Result{}, fmt.Errorf("factory sealing: %w", err)
		}
		result.Verification, result.SealGeneration = "offline-chain", generation
		return result, nil
	}
	checked, err := ops.inspect(ctx, state, mode == "restore")
	if err != nil {
		return Result{}, maintenanceError(fmt.Errorf("read-only factory verification: %w", err))
	}
	if !validSealGeneration(checked.sealGeneration) {
		return Result{}, maintenanceError(errors.New("no verified seal generation"))
	}
	if mode == "restore" {
		recovery, err := ops.replace(ctx, state, checked)
		if err != nil {
			if recovery != "" {
				return Result{}, fmt.Errorf("restore did not confirm safe handoff; old child is %s: %w", recovery, err)
			}
			return Result{}, fmt.Errorf("restore: %w", err)
		}
		result.Recovery = recovery
	}
	if err := ops.schedule(ctx, state); err != nil {
		if result.Recovery != "" {
			return Result{}, fmt.Errorf("active was replaced; old child is %s; boot handoff unconfirmed: %w", result.Recovery, err)
		}
		return Result{}, err
	}
	result.SchemaVersion = 2
	result.Verification = "sealed-metadata"
	result.SealGeneration = checked.sealGeneration
	result.BootNext = result.WindowsBoot
	return result, nil
}
