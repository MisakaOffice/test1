package main

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type diagnosticsSummary struct {
	Terminals int `json:"terminals"`
	Online    int `json:"online"`
	Tasks     int `json:"tasks"`
	Audit     int `json:"audit"`
}

type diagnosticsReport struct {
	ExportedAt time.Time          `json:"exported_at"`
	Endpoint   string             `json:"endpoint,omitempty"`
	Service    string             `json:"service"`
	Summary    diagnosticsSummary `json:"summary"`
	Snapshot   fleet.Snapshot     `json:"snapshot"`
}

func buildDiagnostics(app *desktop) diagnosticsReport {
	serviceKind := "remote"
	if app.local {
		serviceKind = "standalone"
	} else if app.client == nil {
		serviceKind = "disconnected"
	}
	report := diagnosticsReport{
		ExportedAt: time.Now(),
		Endpoint:   app.endpoint,
		Service:    serviceKind,
		Snapshot:   app.data,
		Summary: diagnosticsSummary{
			Terminals: len(app.data.Terminals),
			Tasks:     len(app.data.Tasks),
			Audit:     len(app.data.Audit),
		},
	}
	for _, terminal := range app.data.Terminals {
		if terminal.Online {
			report.Summary.Online++
		}
	}
	return report
}

func writeDiagnostics(output io.Writer, report diagnosticsReport) error {
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

func (app *desktop) exportLogs(ctx *ui.Context) {
	if app.busy {
		return
	}
	report := buildDiagnostics(app)
	app.run(ctx, func(context.Context) func() {
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Title:       "导出诊断日志",
			DefaultPath: "CloudOS-诊断日志-" + time.Now().Format("20060102-150405") + ".json",
			Filters:     []mygo.FileFilter{{Name: "JSON 诊断日志", Extensions: []string{"json"}}},
		})
		if err == nil && path != "" {
			err = saveExport(path, func(output io.Writer) error { return writeDiagnostics(output, report) })
		}
		return func() {
			if err != nil {
				app.problem = "导出日志失败：" + err.Error()
			} else if path != "" {
				app.notice = "诊断日志已导出到 " + path
			}
		}
	})
}
