package factorynative

import (
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestLinuxInspectionBoundaries(t *testing.T) {
	for _, test := range []struct {
		installed bool
		state     string
		layout    string
		files     string
	}{
		{true, "assets-missing", "登记的 P3", "目录文件布局已比对"},
		{false, "assets-missing", "未确认运行于登记的 P3", "目录文件布局已比对"},
		{true, "backing-invalid", "登记的 P3", "不匹配"},
		{true, "busy", "登记的 P3", "目录文件布局已比对"},
		{true, "pending", "登记的 P3", "目录文件布局已比对"},
	} {
		row := systemcatalog.System{Instance: systemcatalog.Instance{OSType: "linux"}, BootState: test.state, BootReason: "原始阻断"}
		addLinuxInspection(&row, test.installed)
		report := row.LinuxInspection
		if report == nil || !strings.Contains(report.Layout, test.layout) || !strings.Contains(report.Assets, test.files) || !strings.Contains(report.Assets, "root.ext4") || !strings.Contains(report.Return, "未检查") || row.Bootable || row.BootState != test.state || row.BootReason != "原始阻断" {
			t.Fatalf("unexpected %s diagnostic: %+v, %+v", test.state, row, report)
		}
	}
}
