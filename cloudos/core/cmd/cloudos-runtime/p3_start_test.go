package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxstore"
	cloudruntime "clouddesktop/cloudos/core/internal/runtime"
)

func TestP3CheckRejectsLateSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ops := p3StartOps{available: func() error { return nil }, check: func(context.Context, string) error {
		cancel()
		return nil
	}}
	args := map[string]json.RawMessage{"source": json.RawMessage(`"linux-p3"`), "instanceId": json.RawMessage(`"0123456789abcdef0123456789abcdef"`)}
	if value, err := ops.run(ctx, "pool-p3-check", args); value != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(value, err)
	}
}

func TestP3CheckPendingTransactionNeverArms(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	ops := p3StartOps{available: func() error { return nil }, check: func(context.Context, string) error { return linuxstore.ErrPendingTx }}
	args := map[string]json.RawMessage{"source": json.RawMessage(`"linux-p3"`), "instanceId": json.RawMessage(`"` + id + `"`)}
	value, err := ops.run(t.Context(), "pool-p3-check", args)
	receipt, ok := value.(map[string]string)
	if err != nil || !ok || receipt["instanceId"] != id || receipt["status"] != "recovery-required" {
		t.Fatal(value, err)
	}
}

func TestP3StartOrderingAndReplay(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	args := func(mode string) map[string]json.RawMessage {
		return map[string]json.RawMessage{"source": json.RawMessage(`"linux-p3"`), "instanceId": json.RawMessage(`"` + id + `"`), "mode": json.RawMessage(`"` + mode + `"`)}
	}
	for _, fault := range []string{"", "check", "hash", "env", "claim", "write", "reboot"} {
		trace := ""
		step := func(name string) error {
			trace += name + " "
			if name == fault {
				return errors.New(name)
			}
			return nil
		}
		claimed := false
		ops := p3StartOps{
			available: func() error {
				if claimed {
					return errors.New("already submitted")
				}
				return nil
			},
			check: func(_ context.Context, got string) error {
				if got != id {
					t.Fatal(got)
				}
				return step("check")
			},
			claim: func() error {
				if claimed {
					return errors.New("already submitted")
				}
				if err := step("claim"); err != nil {
					return err
				}
				claimed = true
				return nil
			},
			arm: func(_ context.Context, got, mode string, available, claim func() error) error {
				if got != id || mode != "persist" {
					t.Fatal(got, mode)
				}
				if err := available(); err != nil {
					return err
				}
				if err := step("hash"); err != nil {
					return err
				}
				if err := step("env"); err != nil {
					return err
				}
				if err := claim(); err != nil {
					return err
				}
				return step("write")
			},
			reboot: func(context.Context) error { return step("reboot") },
		}
		for _, bad := range []map[string]json.RawMessage{nil, args("persist rw"), {"instanceId": json.RawMessage(`"` + id + `"`)}, {"source": json.RawMessage(`"linux-p3"`), "mode": json.RawMessage(`"restore"`)}} {
			if _, err := ops.run(t.Context(), "pool-p3-start", bad); err == nil || trace != "" {
				t.Fatal("invalid input reached guard", trace)
			}
		}
		probe := args("restore")
		delete(probe, "mode")
		_, err := ops.run(t.Context(), "pool-p3-check", probe)
		if trace != "check " || (err != nil) != (fault == "check") {
			t.Fatal(trace, err)
		}
		trace = ""
		_, err = ops.run(t.Context(), "pool-p3-start", args("persist"))
		want := map[string]string{"": "hash env claim write reboot ", "check": "hash env claim write reboot ", "hash": "hash ", "env": "hash env ", "claim": "hash env claim ", "write": "hash env claim write ", "reboot": "hash env claim write reboot "}[fault]
		if trace != want || (err != nil) != (fault != "" && fault != "check") {
			t.Fatal(trace, err)
		}
		var coded *cloudruntime.Error
		if retry := errors.As(err, &coded) && coded.Code == "p3-not-submitted"; retry != !claimed {
			t.Fatalf("%s unexpected retry: %v", fault, err)
		}
		if claimed {
			trace = ""
			if _, err := ops.run(t.Context(), "pool-p3-start", args("persist")); err == nil || trace != "" {
				t.Fatal("replay", trace, err)
			}
		} else {
			fault = ""
			trace = ""
			if _, err := ops.run(t.Context(), "pool-p3-start", args("persist")); err != nil || trace != "hash env claim write reboot " {
				t.Fatal("retry", trace, err)
			}
		}
	}
}

func TestP3AtomicClaim(t *testing.T) {
	marker := p3Marker(filepath.Join(t.TempDir(), "submitted"))
	if err := marker.available(); err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	results := make(chan error, 12)
	start := make(chan struct{})
	for range cap(results) {
		workers.Go(func() { <-start; results <- marker.claim() })
	}
	close(start)
	workers.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		}
	}
	if winners != 1 || marker.available() == nil {
		t.Fatalf("winners=%d", winners)
	}
}

func TestP3DelayedStartRechecksBeforeHash(t *testing.T) {
	marker := p3Marker(filepath.Join(t.TempDir(), "submitted"))
	args := map[string]json.RawMessage{"source": json.RawMessage(`"linux-p3"`), "instanceId": json.RawMessage(`"0123456789abcdef0123456789abcdef"`), "mode": json.RawMessage(`"restore"`)}
	entered, resume := make(chan struct{}), make(chan struct{})
	var hashes, reboots int
	ops := p3StartOps{available: marker.available, claim: marker.claim, reboot: func(context.Context) error { reboots++; return nil }, arm: func(_ context.Context, _, _ string, available, claim func() error) error {
		if err := available(); err != nil {
			return err
		}
		hashes++
		return claim()
	}}
	delayed := ops
	delayed.arm = func(ctx context.Context, id, mode string, available, claim func() error) error {
		close(entered)
		<-resume
		return ops.arm(ctx, id, mode, available, claim)
	}
	done := make(chan error, 1)
	go func() { _, err := delayed.run(t.Context(), "pool-p3-start", args); done <- err }()
	<-entered
	_, winnerErr := ops.run(t.Context(), "pool-p3-start", args)
	close(resume)
	loserErr := <-done
	var retry *cloudruntime.Error
	if winnerErr != nil || loserErr == nil || errors.As(loserErr, &retry) || hashes != 1 || reboots != 1 {
		t.Fatal(winnerErr, loserErr, hashes, reboots)
	}
}
