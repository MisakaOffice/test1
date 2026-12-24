package factorynative

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

func waitForNativeLock(ctx context.Context, try func() (*os.File, error), isPrewarm, active func() bool, yield func() error, normalWait, prewarmWait, poll time.Duration) (*os.File, error) {
	now := time.Now()
	normalDeadline := now.Add(normalWait)
	prewarmDeadline := now.Add(prewarmWait)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := try()
		if err == nil {
			return file, nil
		}
		if isPrewarm() || !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		deadline := normalDeadline
		if active() {
			deadline = prewarmDeadline
			if yieldErr := yield(); yieldErr != nil {
				return nil, errors.Join(err, yieldErr)
			}
		}
		if time.Now().After(deadline) {
			return nil, err
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
