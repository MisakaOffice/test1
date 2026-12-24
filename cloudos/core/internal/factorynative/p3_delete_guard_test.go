package factorynative

import (
	"errors"
	"testing"
)

func TestDeleteP3InstanceGuardedOrder(t *testing.T) {
	trace := ""
	err := deleteP3InstanceGuarded(
		func() error { trace += "verify "; return nil },
		func() error { trace += "clear "; return nil },
		func() error { trace += "remove"; return nil },
	)
	if err != nil || trace != "verify clear remove" {
		t.Fatalf("unexpected order: %q %v", trace, err)
	}

	trace = ""
	verifyErr := errors.New("verify failed")
	if err := deleteP3InstanceGuarded(
		func() error { trace += "verify "; return verifyErr },
		func() error { trace += "clear "; return nil },
		func() error { trace += "remove"; return nil },
	); !errors.Is(err, verifyErr) || trace != "verify " {
		t.Fatalf("verification failure still changed state: %q %v", trace, err)
	}

	trace = ""
	clearErr := errors.New("clear failed")
	if err := deleteP3InstanceGuarded(
		func() error { trace += "verify "; return nil },
		func() error { trace += "clear "; return clearErr },
		func() error { trace += "remove"; return nil },
	); !errors.Is(err, clearErr) || trace != "verify clear " {
		t.Fatalf("default-boot failure still removed the instance: %q %v", trace, err)
	}
}
