package factorynative

import (
	"errors"
	"testing"
)

func TestWindowsChangeClearsDefaultBootBeforeMutation(t *testing.T) {
	trace := ""
	err := applyWindowsInstanceChange(true,
		func() error { trace += "clear "; return nil },
		func() error { trace += "change"; return nil },
	)
	if err != nil || trace != "clear change" {
		t.Fatalf("unexpected order: %q %v", trace, err)
	}

	trace = ""
	err = applyWindowsInstanceChange(false,
		func() error { trace += "clear "; return nil },
		func() error { trace += "change"; return nil },
	)
	if err != nil || trace != "change" {
		t.Fatalf("unexpected no-clear order: %q %v", trace, err)
	}
}

func TestWindowsChangeDoesNotMutateWhenDefaultBootClearFails(t *testing.T) {
	clearErr := errors.New("clear failed")
	trace := ""
	err := applyWindowsInstanceChange(true,
		func() error { trace += "clear "; return clearErr },
		func() error { trace += "change"; return nil },
	)
	if !errors.Is(err, clearErr) || trace != "clear " {
		t.Fatalf("change still ran after clear failure: %q %v", trace, err)
	}
}
