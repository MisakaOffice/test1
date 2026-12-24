package factorynative

import (
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func TestP3InventoryRequiresMatchingPool(t *testing.T) {
	id := disklayout.LinuxPoolIdentity{CloudPARTUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", FSUUID: "12345678-1234-1234-1234-123456789abc"}
	row := linuxstore.Row{InstanceID: strings.Repeat("a", 32), Name: "Debian", SystemID: "debian", DefaultSlot: "v1", Revision: 2, PoolPARTUUID: id.CloudPARTUUID, FSUUID: id.FSUUID}
	result, err := linuxInventoryRow(id, row)
	if err != nil || result.Source != "linux-p3" || result.InstanceID != row.InstanceID || result.Bootable || result.CanDelete || result.DefaultSlot != "V1" {
		t.Fatal(result, err)
	}
	if !strings.Contains(result.BootReason, "检查启动") || !strings.Contains(result.BootReason, "未执行启动预检") {
		t.Fatalf("inventory should distinguish a read-only listing from a boot check: %s", result.BootReason)
	}
	details := linuxInventoryDetails(id, row)
	if !strings.Contains(details.Return, "本次未核验") || !strings.Contains(details.Return, "实际返回") || strings.Contains(details.Return, "不能启动") || !strings.Contains(details.Assets, "未重新读取") {
		t.Fatalf("inspection must not imply permanent refusal or successful return: %+v", details)
	}
	for _, mutate := range []func(*linuxstore.Row){func(row *linuxstore.Row) { row.PoolPARTUUID = id.FSUUID }, func(row *linuxstore.Row) { row.FSUUID = id.CloudPARTUUID }} {
		bad := row
		mutate(&bad)
		if _, err := linuxInventoryRow(id, bad); err == nil {
			t.Fatal("accepted foreign pool receipt")
		}
	}
}
