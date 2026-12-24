package landist

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"clouddesktop/cloudos/core/internal/lanservice"
)

type postExportCheckBackend struct {
	lanservice.Backend
	check func(context.Context) error
}

func (backend postExportCheckBackend) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	if err := backend.Backend.Export(ctx, use); err != nil {
		return err
	}
	return backend.check(ctx)
}

func TestSenderWaitsForExportPostcheckAfterReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("local coordinator with disk fixtures")
	}
	images := fixtureImages(t)
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	cleanupErr := errors.New("fixture WINCACHE unmount failed")
	for _, test := range []struct {
		name    string
		err     error
		cancel  bool
		phase   string
		message string
	}{
		{name: "successful-postcheck", phase: "done"},
		{name: "real-release-error", err: cleanupErr, phase: "failed", message: cleanupErr.Error()},
		{name: "operator-cancel-remains-effective", cancel: true, phase: "cancelled", message: "任务已取消；可用断点保留"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			postcheck := make(chan context.Context, 1)
			release := make(chan struct{})
			backend := postExportCheckBackend{Backend: makeFixtureBackend(t, images[4]), check: func(exportCtx context.Context) error {
				postcheck <- exportCtx
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				if test.cancel {
					return exportCtx.Err()
				}
				if err := exportCtx.Err(); err != nil {
					return fmt.Errorf("WINCACHE offline verdict changed after clean unmount: blkid: %v", err)
				}
				return test.err
			}}
			port := reserveFixturePort(t)
			seed := coordinator(t, nic, port, 11, backend)
			receiver := coordinator(t, nic, port, 12, makeFixtureBackend(t, images[2]))
			enterFaultPair(t, ctx, seed, receiver, nic)
			if offer := sendFaultOffer(t, ctx, seed, receiver); offer.Action != "delta" {
				t.Fatalf("expected an incremental offer, got %+v", offer)
			}
			var exportCtx context.Context
			select {
			case exportCtx = <-postcheck:
			case <-ctx.Done():
				t.Fatal("sender did not reach the post-export check after the authenticated receipt")
			}
			waitCoordinator(t, ctx, receiver, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
			before := wireCommand(t, ctx, seed, lancontrol.Request{Verb: "status"})
			if len(before.Peers) != 1 || !completedPeer(before.Peers[0]) || before.Phase == "done" {
				t.Fatalf("expected a completed peer with sender still in export: %+v", before)
			}
			if test.cancel {
				wireCommand(t, ctx, seed, lancontrol.Request{Verb: "cancel"})
			}
			close(release)
			after := waitCoordinator(t, ctx, seed, func(state lancontrol.Snapshot) bool {
				return state.Phase == "done" || state.Phase == "failed" || state.Phase == "cancelled"
			})
			if len(after.Peers) != 1 || !completedPeer(after.Peers[0]) || after.Phase != test.phase || after.Message != test.message {
				t.Fatalf("sender phase=%q message=%q peers=%+v, want phase=%q message=%q with a completed peer", after.Phase, after.Message, after.Peers, test.phase, test.message)
			}
			if !errors.Is(exportCtx.Err(), context.Canceled) {
				t.Fatal("sender did not release the job context after export returned")
			}
		})
	}
}
