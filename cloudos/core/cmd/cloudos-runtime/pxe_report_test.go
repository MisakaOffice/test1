package main

import (
	"strings"
	"testing"
)

func TestReportDestinationIsOnlyBootServer(t *testing.T) {
	ticket := strings.Repeat("A", 26)
	cmd := "boot=live cloudos.pxe=1 fetch=http://192.168.8.5:9844/live/filesystem.squashfs cloudos.report=" + ticket
	if got := reportURL(cmd); got != "http://192.168.8.5:9844/report/"+ticket {
		t.Fatal(got)
	}
	for _, invalid := range []string{cmd + "/foo", cmd + " cloudos.report=" + ticket, cmd + " fetch=http://example.org", strings.Replace(cmd, "192.168.8.5", "127.0.0.1", 1), strings.Replace(cmd, "9844", "8080", 1), strings.Replace(cmd, "cloudos.pxe=1", "", 1)} {
		if reportURL(invalid) != "" {
			t.Fatal(invalid)
		}
	}
}
