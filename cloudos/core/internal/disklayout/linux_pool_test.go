package disklayout

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

const poolUUID = "12345678-9abc-def0-1234-56789abcdef0"

func TestLinuxPoolMountBoundary(t *testing.T) {
	for target, reject := range map[string]bool{"/": false, "/cloudos-linux-other": false, "/cloudos-linux": true, "/cloudos-linux/.pool.json": true, "/cloudos-linux/instance/v0": true} {
		if err := verifyLinuxPoolMounts([]mountEntry{{Target: target}}); (err != nil) != reject {
			t.Fatalf("mount %s: %v", target, err)
		}
	}
}

func TestLinuxPoolSidecarBoundToExactRegistration(t *testing.T) {
	id := LinuxPoolIdentity{fixtureIdentity.DiskGUID, fixtureIdentity.CloudPARTUUID, poolUUID}
	valid := string(id.sidecar())
	if err := id.verifySidecar(strings.NewReader(valid)); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "{}", valid + "{}", strings.Replace(valid, id.DiskGUID, id.CloudPARTUUID, 1), strings.Replace(valid, id.CloudPARTUUID, id.DiskGUID, 1), strings.Replace(valid, poolUUID, id.DiskGUID, 1), strings.Replace(valid, `"protocol":1`, `"protocol":1,"protocol":1`, 1)} {
		if err := id.verifySidecar(strings.NewReader(invalid)); err == nil {
			t.Fatal("accepted missing, modified or ambiguous sidecar")
		}
	}
}

func TestLinuxPoolIdentityFromP3(t *testing.T) {
	image := make([]byte, 2048)
	image[1080], image[1081] = 0x53, 0xef
	raw, _ := hex.DecodeString(strings.ReplaceAll(poolUUID, "-", ""))
	copy(image[1128:], raw)
	identity, err := linuxPoolIdentity(fixtureIdentity, bytes.NewReader(image))
	if err != nil || identity != (LinuxPoolIdentity{fixtureIdentity.DiskGUID, fixtureIdentity.CloudPARTUUID, poolUUID}) {
		t.Fatalf("identity %+v, %v", identity, err)
	}
	for _, invalid := range [][]byte{image[:1100], make([]byte, 2048), bytes.Clone(image)} {
		clear(invalid[min(1128, len(invalid)):])
		if _, err := linuxPoolIdentity(fixtureIdentity, bytes.NewReader(invalid)); err == nil {
			t.Fatal("accepted absent superblock or nil UUID")
		}
	}
}
