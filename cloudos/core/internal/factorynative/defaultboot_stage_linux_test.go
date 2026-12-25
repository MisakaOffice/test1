//go:build linux

package factorynative

import (
	"os"
	"strings"
	"testing"
)

func TestStageLinuxEFIBootCopiesFilesFromPoolRoot(t *testing.T) {
	id := strings.Repeat("a", 32)
	poolRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer poolRoot.Close()
	espRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer espRoot.Close()
	if err := poolRoot.MkdirAll(id+"/v0", 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kernel", "initrd"} {
		if err := poolRoot.WriteFile(id+"/v0/"+name, []byte(name+" payload"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := stageLinuxEFIBoot(espRoot, poolRoot, id, "v0", "restore"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kernel", "initrd"} {
		data, err := espRoot.ReadFile("EFI/CloudOS/Instances/" + id + "/linux/v0-restore/" + name)
		if err != nil || string(data) != name+" payload" {
			t.Fatalf("%s=%q err=%v", name, data, err)
		}
	}
}
