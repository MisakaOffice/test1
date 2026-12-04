package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestWaitXRejectsExtraArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"wait-x", "--display", ":9"}, &stdout, &stderr); code != 2 {
		t.Fatalf("expected a usage error, got %d: %s", code, stdout.String())
	}
	var reply responseEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.OK || reply.Command != "wait-x" || reply.Error == nil || reply.Error.Message != "wait-x does not accept arguments" {
		t.Fatalf("unexpected response: %s", stdout.String())
	}
}

func TestWaitForXRetriesUntilAuthenticated(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	attempts := 0
	err := waitForX(ctx, time.Millisecond, func(context.Context) error {
		attempts++
		if attempts < 3 {
			return errors.New("X server unavailable")
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("waitForX = %v after %d attempts, want success after 3", err, attempts)
	}
}

func TestWaitForXBoundsAnUnresponsiveProbe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := waitForX(ctx, time.Millisecond, func(probeCtx context.Context) error {
		<-probeCtx.Done()
		return probeCtx.Err()
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForX = %v, want deadline exceeded", err)
	}
}
