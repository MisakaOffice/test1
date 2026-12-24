package factorynative

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestInstanceDeploymentStopsAtFirstFailure(t *testing.T) {
	steps := []string{"preflight", "reserve", "deploy", "verify", "register"}
	for stop := 0; stop <= len(steps); stop++ {
		var calls []string
		failure := errors.New("interrupted")
		step := func(name string) func() error {
			return func() error {
				calls = append(calls, name)
				if len(calls)-1 == stop {
					return failure
				}
				return nil
			}
		}
		entry, err := installInstanceBoot(context.Background(), step(steps[0]), step(steps[1]), step(steps[2]), step(steps[3]), func() (bootEntry, error) { return bootEntry{num: 43}, step(steps[4])() })
		if !reflect.DeepEqual(calls, steps[:min(stop+1, len(steps))]) || stop < len(steps) && (!errors.Is(err, failure) || entry.num != 0) || stop == len(steps) && (err != nil || entry.num != 43) {
			t.Fatalf("stop=%d calls=%v entry=%v err=%v", stop, calls, entry, err)
		}
	}
}
