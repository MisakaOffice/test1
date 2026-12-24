package cloudfleet

import (
	"net"
	"strings"
)

func ethernetCandidates(devices []net.Interface) []net.Interface {
	var candidates []net.Interface
	for _, device := range devices {
		if validMAC(device.HardwareAddr) && device.Flags&net.FlagLoopback == 0 && device.Flags&net.FlagPointToPoint == 0 {
			candidates = append(candidates, device)
		}
	}
	return candidates
}

func hasGlobalIPv4(addresses []net.Addr) bool {
	for _, address := range addresses {
		ip, _, err := net.ParseCIDR(address.String())
		if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
			return true
		}
	}
	return false
}

func parseInterfaceIPMode(name, content string) string {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 || fields[0] != "iface" || fields[1] != name || fields[2] != "inet" {
			continue
		}
		switch fields[3] {
		case "dhcp":
			return "自动"
		case "static", "manual":
			return "手动"
		}
	}
	return ""
}

func parseNetworkManagerIPMode(name, content string) string {
	matched := false
	method := ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "interface-name="):
			matched = strings.TrimPrefix(line, "interface-name=") == name
		case strings.HasPrefix(line, "method="):
			method = strings.TrimPrefix(line, "method=")
		}
	}
	if !matched {
		return ""
	}
	switch method {
	case "auto":
		return "自动"
	case "manual":
		return "手动"
	}
	return ""
}
