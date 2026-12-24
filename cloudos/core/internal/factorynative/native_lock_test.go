package factorynative

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestWaitForNativeLockCancelsWithContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := waitForNativeLock(ctx, func() (*os.File, error) {
		return nil, syscall.EWOULDBLOCK
	}, func() bool { return false }, func() bool { return false }, func() error {
		t.Fatal("unexpected prewarm yield")
		return nil
	}, time.Second, time.Second, 10*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) > 300*time.Millisecond {
		t.Fatalf("err=%v elapsed=%v", err, time.Since(started))
	}
}

func TestWaitForNativeLockExtendsWhenPrewarmAppears(t *testing.T) {
	attempts := 0
	yields := 0
	active := false
	started := time.Now()
	lock, err := waitForNativeLock(context.Background(), func() (*os.File, error) {
		attempts++
		if attempts == 2 {
			active = true
		}
		if attempts < 6 {
			return nil, syscall.EWOULDBLOCK
		}
		return os.NewFile(0, "test-lock"), nil
	}, func() bool { return false }, func() bool { return active }, func() error {
		yields++
		return nil
	}, 30*time.Millisecond, 500*time.Millisecond, 10*time.Millisecond)
	if err != nil || lock == nil || attempts != 6 || yields != 4 || time.Since(started) < 45*time.Millisecond {
		t.Fatalf("lock=%v err=%v attempts=%d yields=%d elapsed=%v", lock, err, attempts, yields, time.Since(started))
	}
}
