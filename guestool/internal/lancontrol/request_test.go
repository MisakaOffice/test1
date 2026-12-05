package lancontrol

import (
	"strings"
	"testing"
)

func TestCommandInputsAreClosedAndBounded(t *testing.T) {
	for _, tc := range []struct {
		verb, body string
		valid      bool
	}{
		{"enter", `{"role":"sender","interface":"eth0"}`, true}, {"status", `{}`, true},
		{"discard", `{}`, true}, {"discard", `{"path":"/"}`, false},
		{"status", `{"role":"sender"}`, false}, {"lookup", `{"ip":"8.8.8.8"}`, true},
		{"enter", `{"role":"sender","interface":"../../dev/sda"}`, false}, {"enter", `{"role":"sender","role":"receiver","interface":"eth0"}`, false},
		{"leave", `{} {}`, false}, {"interfaces", `null`, false}, {"send", `{"peers":[],"topology":"p2p"}`, false},
		{"send", `{"peers":["a","a"],"topology":"chain"}`, false}, {"start-process", `{}`, false}, {"status", strings.Repeat(" ", 17000) + `{}`, false},
	} {
		if _, err := Parse(tc.verb, strings.NewReader(tc.body)); (err == nil) != tc.valid {
			t.Errorf("%s %s: %v", tc.verb, tc.body[:min(60, len(tc.body))], err)
		}
	}
}
