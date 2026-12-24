package main

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
)

func TestTrayIcon(test *testing.T) {
	icon, err := png.Decode(bytes.NewReader(trayIcon()))
	if err != nil || icon.Bounds().Dx() != 32 {
		test.Fatal("invalid tray icon", err)
	}
}

func TestIPCRefreshAndSave(test *testing.T) {
	state := sampleDesktop()
	updates := make(chan func(), 3)
	client := services{
		status: func(context.Context) (fleet.LocalStatus, error) {
			return fleet.LocalStatus{Terminal: fleet.Terminal{Name: "更新成功"}}, nil
		},
		configure: func(context.Context, fleet.Settings) error { return errors.New("private-token") },
		available: func() bool { return false },
	}
	state.bind(test.Context(), client, func(update func()) { updates <- update }, func([]fleet.Task) {})
	wait := func() {
		test.Helper()
		select {
		case update := <-updates:
			update()
		case <-time.After(3 * time.Second):
			test.Fatal("missing IPC result")
		}
	}
	state.refresh()
	wait()
	if state.refreshing || state.draft.Name != "更新成功" {
		test.Fatal("status not applied")
	}
	state.dirty = true
	state.save(fleet.Settings{EnrollmentToken: "private-token"})
	wait()
	if state.busy || !state.failed || state.feedback == "private-token" || !state.dirty {
		test.Fatal("unsafe settings error")
	}
}
