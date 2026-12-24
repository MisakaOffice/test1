package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVMwareAllowsFirmwareOneShotBoot(t *testing.T) {
	const vmx = ".encoding = \"GBK\"\r\nfirmware = \"efi\"\r\n# bios.bootOrder = \"cdrom,hdd\"\r\nscsi0:1.fileName = \"disk.vmdk\"\r\n"
	for _, example := range []struct {
		name, extra string
		wantError   bool
	}{
		{"firmware owns boot selection", "", false},
		{"D15 forced optical returned to CloudOS", "bios.bootOrder = \"cdrom,hdd\"\r\n", true},
		{"case and whitespace", "  BIOS.BOOTORDER\t= \"hdd,cdrom\"\r\n", true},
		{"EFI device override", "efi.bootOrder = \"cdrom\"\r\n", true},
		{"not a directive", "annotation = \"bios.bootOrder\"\r\n", false},
		{"ambiguous firmware", "firmware = \"bios\"\r\n", true},
	} {
		t.Run(example.name, func(t *testing.T) {
			if err := checkVMX(strings.NewReader(vmx + example.extra)); (err != nil) != example.wantError {
				t.Fatalf("checkVMX: err=%v, wantError=%t", err, example.wantError)
			}
		})
	}
	for _, input := range [][]byte{nil, []byte("firmware = \"bios\"\n"), []byte("firmware = \"efi\"\n" + strings.Repeat(".", 65<<10))} {
		if err := checkVMX(bytes.NewReader(input)); err == nil {
			t.Fatal("invalid or unreadable VMX passed")
		}
	}
}
