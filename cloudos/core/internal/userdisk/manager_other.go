//go:build !linux

package userdisk

import "context"

func (Manager) operate(context.Context, Owner, int64, bool) (Status, error) {
	return Status{State: StateUnavailable}, ErrUnsupported
}

func (Manager) commitments(context.Context) (int64, error) {
	return 0, ErrUnsupported
}
