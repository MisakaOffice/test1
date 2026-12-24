package main

import (
	"context"
	"strings"
	"testing"
)

func TestPocAcceptsExplicitInstanceModesBeforeFixtureSetup(t *testing.T) {
	for _, test := range []struct{ alpha, beta, want string }{
		{"persist", "restore", "provide a new output directory"},
		{"draft", "restore", "invalid layer selection"},
		{"restore", "", "invalid layer selection"},
	} {
		err := run(context.Background(), []string{"poc", "--alpha-mode", test.alpha, "--beta-mode", test.beta})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s/%s: got %v; want %s", test.alpha, test.beta, err, test.want)
		}
	}
}
