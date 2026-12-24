//go:build !linux

package main

import (
	"clouddesktop/cloudos/core/internal/lancontrol"
	"errors"
)

func runLAN(req lancontrol.Request) (lancontrol.Snapshot, error) {
	if req.Verb == "status" || req.Verb == "interfaces" {
		return lancontrol.Off()
	}
	return lancontrol.Snapshot{}, errors.New("同传仅在 CloudOS 启用")
}
func lanWorker() error { return errors.New("同传仅在 CloudOS 启用") }
