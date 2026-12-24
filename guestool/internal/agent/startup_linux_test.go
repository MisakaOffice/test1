package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxInitialConfig(test *testing.T) {
	if os.Geteuid() != 0 {
		test.Skip("requires root-owned temporary directory")
	}
	path := filepath.Join(test.TempDir(), "guestool", "agent.json")
	if err := ensureInitialConfig(path); err != nil {
		test.Fatal(err)
	}
	config, err := LoadConfig(path)
	if err != nil || !config.AutoJoin || config.AllowPower || config.ServerURL != "" {
		test.Fatal("incorrect first launch", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		test.Fatal("unsafe permissions", err)
	}
	weak := test.TempDir()
	if err := os.Chmod(weak, 0755); err != nil {
		test.Fatal(err)
	}
	if err := ensureInitialConfig(filepath.Join(weak, "agent.json")); err == nil {
		test.Fatal("accepted unsafe configuration directory")
	}
}
