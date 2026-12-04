package datamount

import (
	"encoding/binary"
	"testing"
)

func TestSelectSingleActiveConsoleSession(t *testing.T) {
	active := interactiveSession{id: 4, state: wtsActive, signedIn: true}
	for _, test := range []struct {
		name     string
		console  uint32
		sessions []interactiveSession
		want     uint32
		reject   bool
	}{
		{"console session", 4, []interactiveSession{active, {id: 9, state: wtsListen}}, 4, false},
		{"no login", 4, []interactiveSession{{id: 4, state: wtsConnected}}, 0, false},
		{"not on console", 8, []interactiveSession{active}, 0, true},
		{"console missing", ^uint32(0), []interactiveSession{active}, 0, true},
		{"another disconnected login", 4, []interactiveSession{active, {id: 5, state: wtsDisconnected, signedIn: true}}, 0, true},
		{"concurrent active session", 4, []interactiveSession{active, {id: 5, state: wtsActive, signedIn: true}}, 0, true},
		{"duplicate session", 4, []interactiveSession{active, active}, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			id, err := selectInteractive(test.console, test.sessions)
			if id != test.want || (err != nil) != test.reject {
				t.Fatalf("got %d %v, want %d, reject %v", id, err, test.want, test.reject)
			}
		})
	}
}

func TestUnlockedConsoleCheckBindsSessionID(t *testing.T) {
	data := make([]byte, 20)
	binary.LittleEndian.PutUint32(data, 1)
	binary.LittleEndian.PutUint32(data[8:], 4)
	binary.LittleEndian.PutUint32(data[16:], 1)
	if !unlockedConsole(4, data) {
		t.Fatal("valid console data rejected")
	}
	if unlockedConsole(9, data) || unlockedConsole(4, data[:17]) {
		t.Fatal("invalid console data accepted")
	}
	data[16] = 0
	if unlockedConsole(4, data) {
		t.Fatal("locked console accepted")
	}
}
