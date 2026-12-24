package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
)

func TestDiagnosticsReport(t *testing.T) {
	app := newDesktop(t.Context(), "test")
	app.local = true
	app.endpoint = "http://127.0.0.1:9843"
	app.data = fleet.Snapshot{
		Terminals: []fleet.Terminal{{ID: 1, Name: "在线终端", Online: true}, {ID: 2, Name: "离线终端"}},
		Tasks:     []fleet.Task{{ID: 7, TerminalID: 1, Type: "notify", Status: "success"}},
		Audit:     []fleet.Audit{{At: time.Now(), Actor: "admin", Action: "dispatch", Detail: "device:1"}},
	}
	report := buildDiagnostics(app)
	if report.Service != "standalone" || report.Endpoint != app.endpoint || report.Summary.Terminals != 2 || report.Summary.Online != 1 || report.Summary.Tasks != 1 || report.Summary.Audit != 1 {
		t.Fatalf("unexpected report summary: %+v", report)
	}
	var output bytes.Buffer
	if err := writeDiagnostics(&output, report); err != nil {
		t.Fatal(err)
	}
	var decoded diagnosticsReport
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Summary != report.Summary || len(decoded.Snapshot.Terminals) != 2 || decoded.Snapshot.Tasks[0].ID != 7 {
		t.Fatalf("unexpected diagnostics output: %s", output.String())
	}
	if strings.Contains(strings.ToLower(output.String()), "terminal_token") || strings.Contains(strings.ToLower(output.String()), "admin_token") {
		t.Fatal("diagnostics output contains credentials")
	}
}
