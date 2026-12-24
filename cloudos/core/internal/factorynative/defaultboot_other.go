//go:build !linux

package factorynative

import (
	"context"
	"errors"
)

type DefaultBootStatus struct {
	Configured    bool   `json:"configured"`
	Kind          string `json:"kind,omitempty"`
	InstanceID    string `json:"instanceId,omitempty"`
	PoolID        string `json:"poolId,omitempty"`
	Slot          string `json:"slot,omitempty"`
	Mode          string `json:"mode,omitempty"`
	TimeoutMS     uint32 `json:"timeoutMs,omitempty"`
	Label         string `json:"label,omitempty"`
	SelectorReady bool   `json:"selectorReady"`
	Reason        string `json:"reason,omitempty"`
}

func DefaultBootStatusRead(context.Context) (DefaultBootStatus, error) {
	return DefaultBootStatus{}, errors.ErrUnsupported
}

func SetDefaultBoot(context.Context, string, string) (DefaultBootStatus, error) {
	return DefaultBootStatus{}, errors.ErrUnsupported
}

func ClearDefaultBoot(context.Context) (DefaultBootStatus, error) {
	return DefaultBootStatus{}, errors.ErrUnsupported
}

func ClearDefaultBootForInstance(context.Context, string, string) error {
	return errors.ErrUnsupported
}

func ClearDefaultBootForInstanceLocked(context.Context, string, string) error {
	return errors.ErrUnsupported
}

func RefreshDefaultBootForLinux(context.Context, string) error {
	return errors.ErrUnsupported
}

func RefreshDefaultBootLabel(context.Context, string, string) error {
	return errors.ErrUnsupported
}
