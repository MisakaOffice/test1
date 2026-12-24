package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutoJoinPreset(test *testing.T) {
	directory := filepath.Join("..", "..", "packaging")
	config, err := LoadConfig(filepath.Join(directory, "agent.example.json"))
	if err != nil || !config.AutoJoin || config.ServerURL != "" || config.EnrollmentToken != "" || config.AllowPower {
		test.Fatal("expected unbound automatic preset", err)
	}
	install, err := os.ReadFile(filepath.Join(directory, "windows-service-install.ps1"))
	if err != nil || !strings.Contains(string(install), `"auto_join":true`) || !strings.Contains(string(install), "CreateNew") {
		test.Fatal("missing exclusive Windows automatic preset", err)
	}
}

func TestInitialConfigNoOverwrite(test *testing.T) {
	path := filepath.Join(test.TempDir(), "agent.json")
	manual := `{"server_url":"https://manual.example"}`
	if err := os.WriteFile(path, []byte(manual), 0600); err != nil {
		test.Fatal(err)
	}
	if err := ensureInitialConfig(path); err != nil {
		test.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != manual {
		test.Fatal("overwrote existing policy", err)
	}
}
