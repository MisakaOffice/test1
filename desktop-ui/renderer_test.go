package desktopui

import (
	"os"
	"testing"
)

func TestLinuxVirtualDisplayRenderer(t *testing.T) {
	for _, test := range []struct{ platform, setting, want string }{{"windows", "", ""}, {"linux", "", "1"}, {"linux", "0", "0"}} {
		t.Setenv("MYGO_GPU", test.setting)
		prepareRenderer(test.platform)
		if actual := os.Getenv("MYGO_GPU"); actual != test.want {
			t.Fatalf("%s: got %q, want %q", test.platform, actual, test.want)
		}
	}
}
