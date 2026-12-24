package inventory

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"clouddesktop/shared/fleet"
	"github.com/shirou/gopsutil/v4/host"
)

func systemRoot() string { return "/" }

func sysValue(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}

func platformHardware(info *fleet.Inventory) {
	const dmi = "/sys/class/dmi/id/"
	info.Board = strings.TrimSpace(sysValue(dmi+"board_vendor") + " " + sysValue(dmi+"board_name"))
	if info.Board == "" {
		info.Board = strings.TrimRight(sysValue("/proc/device-tree/model"), "\x00")
	}
	var models []string
	devices, _ := filepath.Glob("/sys/bus/pci/devices/*")
	for _, device := range devices {
		if !strings.HasPrefix(sysValue(device+"/class"), "0x03") {
			continue
		}
		vendor := strings.TrimPrefix(sysValue(device+"/vendor"), "0x")
		model := strings.TrimPrefix(sysValue(device+"/device"), "0x")
		label := vendor + ":" + model
		if driver, err := os.Readlink(device + "/driver"); err == nil {
			label = filepath.Base(driver) + " " + label
		}
		models = append(models, label)
	}
	info.GPU = strings.Join(models, ", ")
	info.Resolution = strings.Replace(sysValue("/sys/class/graphics/fb0/virtual_size"), ",", "x", 1)
}

func loggedIn(ctx context.Context) bool {
	users, _ := host.UsersWithContext(ctx)
	if len(users) != 0 {
		return true
	}
	sessions, _ := filepath.Glob("/run/systemd/sessions/*")
	for _, session := range sessions {
		data := "\n" + sysValue(session) + "\n"
		if strings.Contains(data, "\nCLASS=user\n") && strings.Contains(data, "\nACTIVE=1\n") {
			return true
		}
	}
	return false
}

func detectIPMode(ctx context.Context, mac, ip string) string {
	interfaces, _ := net.Interfaces()
	for _, adapter := range interfaces {
		if adapter.Flags&net.FlagUp == 0 || adapter.Flags&net.FlagLoopback != 0 {
			continue
		}
		matched := mac != "" && strings.EqualFold(adapter.HardwareAddr.String(), mac)
		if !matched && ip != "" {
			addresses, _ := adapter.Addrs()
			for _, address := range addresses {
				candidate, _, err := net.ParseCIDR(address.String())
				if err == nil && candidate.String() == ip {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		if _, err := os.Stat(filepath.Join("/run/systemd/netif/leases", strconv.Itoa(adapter.Index))); err == nil {
			return "自动"
		}
		if mode := parseInterfacesIPMode(adapter.Name, readInventoryFiles("/etc/network/interfaces", "/etc/network/interfaces.d/*")); mode != "" {
			return mode
		}
		for _, path := range globInventoryFiles("/etc/NetworkManager/system-connections/*") {
			if mode := parseNetworkManagerIPMode(adapter.Name, readInventoryFile(path)); mode != "" {
				return mode
			}
		}
		return ""
	}
	return ""
}

func readInventoryFiles(paths ...string) string {
	var builder strings.Builder
	for _, pattern := range paths {
		for _, path := range globInventoryFiles(pattern) {
			builder.WriteString(readInventoryFile(path))
			builder.WriteByte('\n')
		}
	}
	return builder.String()
}

func globInventoryFiles(pattern string) []string {
	paths, _ := filepath.Glob(pattern)
	return paths
}

func readInventoryFile(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	data := make([]byte, 64<<10)
	count, _ := file.Read(data)
	return string(data[:count])
}
