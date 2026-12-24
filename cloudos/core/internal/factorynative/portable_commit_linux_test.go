package factorynative

import (
	"context"
	"errors"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/baseline"
)

func TestFinishPortableImport(t *testing.T) {
	recheckError := errors.New("blkid: context canceled")
	identityError := errors.New("deployment disk changed")
	rollbackError := errors.New("cannot confirm abort")
	commitError := errors.New("cannot confirm persisted baseline catalog")
	for _, test := range []struct {
		name           string
		cancel         bool
		recheckErr     error
		rollbackErr    error
		commitErr      error
		wantErr        error
		wantAbort      bool
		wantCommit     bool
		wantDiagnostic string
	}{
		{name: "cancel-during-recheck", cancel: true, recheckErr: recheckError, wantErr: context.Canceled, wantAbort: true},
		{name: "cancel-after-recheck", cancel: true, wantErr: context.Canceled, wantAbort: true},
		{name: "uncancelled-recheck-failure", recheckErr: identityError, wantErr: baseline.ErrPending},
		{name: "rollback-unconfirmed", cancel: true, recheckErr: recheckError, rollbackErr: rollbackError, wantErr: baseline.ErrPending, wantAbort: true, wantDiagnostic: "cannot confirm abort"},
		{name: "committed", wantCommit: true},
		{name: "commit-unconfirmed", commitErr: commitError, wantErr: commitError, wantCommit: true, wantDiagnostic: "commit outcome is unconfirmed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var aborted, committed bool
			err := finishPortableImport(ctx, func(ctx context.Context) error {
				if test.cancel {
					cancel()
				}
				return test.recheckErr
			}, func() error {
				aborted = true
				return test.rollbackErr
			}, func() error {
				committed = true
				cancel()
				return test.commitErr
			})
			if aborted != test.wantAbort || committed != test.wantCommit || !errors.Is(err, test.wantErr) {
				t.Fatalf("abort=%v commit=%v err=%v; want abort=%v commit=%v err=%v", aborted, committed, err, test.wantAbort, test.wantCommit, test.wantErr)
			}
			if test.wantDiagnostic != "" && !strings.Contains(err.Error(), test.wantDiagnostic) {
				t.Errorf("error %q does not contain %q", err, test.wantDiagnostic)
			}
			if test.rollbackErr != nil && errors.Is(err, context.Canceled) {
				t.Errorf("unconfirmed rollback must not be reported as a clean cancel: %v", err)
			}
		})
	}
}
