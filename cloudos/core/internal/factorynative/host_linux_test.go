//go:build linux

package factorynative

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestAcquireNativeLockWaitsForTransientContention(t *testing.T) {
	attempts := 0
	want := errors.New("locked")
	lock, err := acquireNativeLock(func() (*os.File, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.Join(want, syscall.EWOULDBLOCK)
		}
		return os.NewFile(0, "test-lock"), nil
	}, func() bool { return false }, func() bool { return false }, func() error {
		t.Fatal("unexpected prewarm yield")
		return nil
	}, 500*time.Millisecond)
	if err != nil || lock == nil || attempts != 3 {
		t.Fatalf("lock=%v err=%v attempts=%d", lock, err, attempts)
	}
}

func TestAcquireNativeLockYieldsActivePrewarm(t *testing.T) {
	attempts, yields := 0, 0
	active := true
	lock, err := acquireNativeLock(func() (*os.File, error) {
		attempts++
		if attempts == 1 {
			return nil, syscall.EWOULDBLOCK
		}
		return os.NewFile(0, "test-lock"), nil
	}, func() bool { return false }, func() bool { return active }, func() error {
		yields++
		active = false
		return nil
	}, 500*time.Millisecond)
	if err != nil || lock == nil || attempts != 2 || yields != 1 {
		t.Fatalf("lock=%v err=%v attempts=%d yields=%d", lock, err, attempts, yields)
	}
}

func TestAcquireNativeLockTimesOutAndWrapsBusy(t *testing.T) {
	attempts := 0
	started := time.Now()
	_, err := acquireNativeLock(func() (*os.File, error) {
		attempts++
		return nil, errors.Join(errors.New("busy"), syscall.EWOULDBLOCK)
	}, func() bool { return false }, func() bool { return false }, func() error {
		t.Fatal("unexpected prewarm yield")
		return nil
	}, 60*time.Millisecond)
	if !errors.Is(err, syscall.EWOULDBLOCK) || attempts < 2 || time.Since(started) < 50*time.Millisecond {
		t.Fatalf("err=%v attempts=%d elapsed=%v", err, attempts, time.Since(started))
	}
}

func TestAcquireNativeLockPrewarmDoesNotWait(t *testing.T) {
	attempts := 0
	_, err := acquireNativeLock(func() (*os.File, error) {
		attempts++
		return nil, syscall.EWOULDBLOCK
	}, func() bool { return true }, func() bool { return true }, func() error {
		t.Fatal("prewarm child must not yield itself")
		return nil
	}, time.Second)
	if !errors.Is(err, syscall.EWOULDBLOCK) || attempts != 1 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
}
