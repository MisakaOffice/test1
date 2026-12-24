//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaitPrewarmYieldWaitsForRequester(t *testing.T) {
	path := filepath.Join(t.TempDir(), "yield")
	if err := os.WriteFile(path, []byte("42\n"), 0600); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_ = os.Remove(path)
	}()
	started := time.Now()
	waitPrewarmYield(path, 5*time.Second)
	if elapsed := time.Since(started); elapsed < 100*time.Millisecond || elapsed >= time.Second {
		t.Fatalf("waited %v for the requester", elapsed)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("requester yield file still present: %v", err)
	}
}

func TestWaitPrewarmYieldDropsStaleRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "yield")
	if err := os.WriteFile(path, []byte("42\n"), 0600); err != nil {
		t.Fatal(err)
	}
	waitPrewarmYield(path, 120*time.Millisecond)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale yield request was kept: %v", err)
	}
}
