package inventory

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"clouddesktop/shared/fleet"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func systemRoot() string {
	dir, _ := windows.GetSystemDirectory()
	return filepath.VolumeName(dir) + `\`
}

func regString(path, field string) string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	value, _, _ := key.GetStringValue(field)
	return strings.TrimSpace(value)
}

func platformHardware(info *fleet.Inventory) {
	const bios = `HARDWARE\DESCRIPTION\System\BIOS`
	info.Board = strings.TrimSpace(regString(bios, "BaseBoardManufacturer") + " " + regString(bios, "BaseBoardProduct"))
	if info.CPU == "" {
		info.CPU = regString(`HARDWARE\DESCRIPTION\System\CentralProcessor\0`, "ProcessorNameString")
	}
	const display = `SYSTEM\CurrentControlSet\Control\Class\{4d36e968-e325-11ce-bfc1-08002be10318}`
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, display, registry.ENUMERATE_SUB_KEYS)
	if err == nil {
		names, _ := key.ReadSubKeyNames(-1)
		key.Close()
		var models []string
		for _, name := range names {
			model := regString(display+`\`+name, "DriverDesc")
			if model != "" && !slices.Contains(models, model) {
				models = append(models, model)
			}
		}
		info.GPU = strings.Join(models, ", ")
	}
	metric := windows.NewLazySystemDLL("user32.dll").NewProc("GetSystemMetrics")
	if metric.Find() == nil {
		width, _, _ := metric.Call(0)
		height, _, _ := metric.Call(1)
		if width > 0 && height > 0 {
			info.Resolution = fmt.Sprintf("%dx%d", width, height)
		}
	}
}

func loggedIn(context.Context) bool {
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count) != nil {
		return false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	for _, session := range unsafe.Slice(sessions, count) {
		if session.State == windows.WTSActive && session.SessionID != 0 {
			return true
		}
	}
	return false
}

func detectIPMode(_ context.Context, mac, ip string) string {
	_ = mac
	base, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces`, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer base.Close()
	names, _ := base.ReadSubKeyNames(-1)
	for _, name := range names {
		key, err := registry.OpenKey(base, name, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		dhcpIP, _, _ := key.GetStringValue("DhcpIPAddress")
		staticIPs, _, _ := key.GetStringsValue("IPAddress")
		enabled, _, _ := key.GetIntegerValue("EnableDHCP")
		key.Close()
		matched := ip != "" && (dhcpIP == ip || slices.Contains(staticIPs, ip))
		if !matched {
			continue
		}
		if enabled == 1 {
			return "自动"
		}
		return "手动"
	}
	return ""
}
