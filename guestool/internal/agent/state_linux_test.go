package agent

import (
	"os"
	"testing"
)

func protectFixture(test *testing.T, path string, weak bool) {
	test.Helper()
	if os.Geteuid() != 0 {
		test.Skip("private directory fixture requires root ownership")
	}
	if weak {
		if err := os.Chmod(path, 0755); err != nil {
			test.Fatal(err)
		}
	}
}
