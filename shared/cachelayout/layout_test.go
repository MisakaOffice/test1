package cachelayout

import (
	"path"
	"strings"
	"testing"
)

func TestInstanceIsolation(t *testing.T) {
	const id = "4bb079cbba94323930dfecd5aef27430"
	if LinuxDir(id) != "Linux-"+id || WindowsDir(id) != "Windows-"+id || path.Join(Systems, WindowsDir(id)) == Factory {
		t.Fatal("unexpected instance directory")
	}
	if strings.ReplaceAll(FactoryActive, `\`, "/") != "/"+Factory+"/active.vhdx" {
		t.Fatal("BCD target disagrees with factory layout")
	}
	for _, bad := range []string{"", "factory", strings.Repeat("0", 32), "../" + id, id + ".", strings.ToUpper(id), id + `:stream`, id + `\other`} {
		if ValidID(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}
