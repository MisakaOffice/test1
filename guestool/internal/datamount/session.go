package datamount

import (
	"encoding/binary"
	"errors"
)

const (
	wtsActive       = 0
	wtsConnected    = 1
	wtsDisconnected = 4
	wtsListen       = 6
)

type interactiveSession struct {
	id       uint32
	state    uint32
	signedIn bool
}

func unlockedConsole(id uint32, data []byte) bool {
	return len(data) >= 20 && binary.LittleEndian.Uint32(data) == 1 && binary.LittleEndian.Uint32(data[8:]) == id &&
		binary.LittleEndian.Uint32(data[12:]) == wtsActive && binary.LittleEndian.Uint32(data[16:]) == 1
}

func selectInteractive(console uint32, sessions []interactiveSession) (uint32, error) {
	var active uint32
	seen := make(map[uint32]bool)
	for _, candidate := range sessions {
		if seen[candidate.id] {
			return 0, errors.New("duplicate WTS session ID")
		}
		seen[candidate.id] = true
		if candidate.id == 0 || !candidate.signedIn {
			continue
		}
		if active != 0 || candidate.state != wtsActive || candidate.id != console {
			return 0, errors.New("a single active local console logon could not be established")
		}
		active = candidate.id
	}
	return active, nil
}
