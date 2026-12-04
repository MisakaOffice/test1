package main

import (
	"strings"
	"testing"
)

func TestPortableRequestsBindOneSystemAndVolume(t *testing.T) {
	media := "media-" + strings.Repeat("a", 64)
	file := "LTSC-20261205.cloudos.qcow2"
	for _, test := range []struct {
		op   string
		args []string
		ok   bool
	}{
		{"devices", []string{"win10-ltsc"}, true}, {"export", []string{"win10-ltsc", media}, true},
		{"preview", []string{"win10-ltsc", media, file}, true}, {"import", []string{"win10-ltsc", media, file, strings.Repeat("b", 64)}, true},
		{"status", []string{"win10-ltsc", strings.Repeat("c", 32)}, true}, {"export", []string{"win10-ltsc", "/dev/sda"}, false},
		{"import", []string{"win10-ltsc", media, "../" + file, strings.Repeat("b", 64)}, false}, {"preview", []string{"win10-ltsc", media, "disk.qcow2"}, false},
		{"import", []string{"win10-ltsc", media, file}, false}, {"worker", []string{"win10-ltsc"}, false},
	} {
		if _, err := parsePortableRequest("desktop-portable-"+test.op, test.args); (err == nil) != test.ok {
			t.Errorf("%s %v: %v", test.op, test.args, err)
		}
	}
}
