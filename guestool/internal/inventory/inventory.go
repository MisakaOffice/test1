package inventory

import (
	"context"
	"net"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	psnet "github.com/shirou/gopsutil/v4/net"
)

var Version = "1.0.0"

type Sampler struct {
	hardware fleet.Inventory
	refresh  time.Time
	previous psnet.IOCountersStat
	last     time.Time
}

func (sampler *Sampler) Sample(ctx context.Context, server, preferredMAC string) (fleet.Inventory, fleet.Metrics) {
	if time.Now().After(sampler.refresh) {
		info := fleet.Inventory{OS: runtime.GOOS, AgentVersion: Version, Cores: runtime.NumCPU()}
		platform, _, version, _ := host.PlatformInformationWithContext(ctx)
		info.Version = strings.TrimSpace(platform + " " + version)
		if info.Version == "" {
			info.Version, _ = host.KernelVersionWithContext(ctx)
		}
		if processors, err := cpu.InfoWithContext(ctx); err == nil && len(processors) > 0 {
			info.CPU = strings.TrimSpace(processors[0].ModelName)
		}
		platformHardware(&info)
		info.DeviceType = classifyDeviceType(info)
		sampler.hardware = info
		sampler.refresh = time.Now().Add(5 * time.Minute)
	}
	info := sampler.hardware
	info.Hostname, _ = os.Hostname()
	adapter := localAddress(ctx, server, preferredMAC)
	info.MAC = adapter.mac
	if adapter.ip != nil {
		info.IP = adapter.ip.String()
	}
	info.IPMode = detectIPMode(ctx, info.MAC, info.IP)
	var metrics fleet.Metrics
	metrics.LoggedIn = loggedIn(ctx)
	metrics.UptimeSeconds, _ = host.UptimeWithContext(ctx)
	if usage, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(usage) > 0 {
		metrics.CPUPercent = usage[0]
	}
	if memory, err := mem.VirtualMemoryWithContext(ctx); err == nil {
		info.MemoryBytes = memory.Total
		metrics.MemoryPercent = memory.UsedPercent
	}
	if usage, err := disk.UsageWithContext(ctx, systemRoot()); err == nil {
		info.DiskBytes = usage.Total
		metrics.DiskFreeBytes = usage.Free
		metrics.DiskPercent = usage.UsedPercent
	}
	if counters, err := psnet.IOCountersWithContext(ctx, false); err == nil && len(counters) > 0 {
		now := time.Now()
		if !sampler.last.IsZero() {
			elapsed := now.Sub(sampler.last)
			metrics.RXBytesPerSec = rate(sampler.previous.BytesRecv, counters[0].BytesRecv, elapsed)
			metrics.TXBytesPerSec = rate(sampler.previous.BytesSent, counters[0].BytesSent, elapsed)
		}
		sampler.previous, sampler.last = counters[0], now
	}
	return info, metrics
}

func classifyDeviceType(info fleet.Inventory) string {
	hardware := strings.ToLower(strings.Join([]string{info.Board, info.CPU, info.GPU}, " "))
	for _, marker := range []string{"vmware", "virtualbox", "qemu", "kvm", "hyper-v", "xen", "parallels", "bochs"} {
		if strings.Contains(hardware, marker) {
			return "虚拟机"
		}
	}
	if strings.TrimSpace(info.Board) != "" {
		return "物理机"
	}
	return ""
}

func parseInterfacesIPMode(name, content string) string {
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

func rate(before, after uint64, elapsed time.Duration) uint64 {
	if after < before || elapsed <= 0 {
		return 0
	}
	return uint64(float64(after-before) / elapsed.Seconds())
}

type address struct {
	mac string
	ip  net.IP
}

func localAddress(ctx context.Context, server, preferredMAC string) address {
	var route net.IP
	if endpoint, err := url.Parse(server); err == nil && endpoint.Hostname() != "" {
		dialer := net.Dialer{Timeout: 500 * time.Millisecond}
		if conn, err := dialer.DialContext(ctx, "udp", net.JoinHostPort(endpoint.Hostname(), "443")); err == nil {
			route = conn.LocalAddr().(*net.UDPAddr).IP
			conn.Close()
		}
	}
	var candidates []address
	interfaces, _ := net.Interfaces()
	for _, adapter := range interfaces {
		if adapter.Flags&net.FlagUp == 0 || adapter.Flags&net.FlagLoopback != 0 || len(adapter.HardwareAddr) != 6 || adapter.HardwareAddr[0]&1 != 0 {
			continue
		}
		addresses, _ := adapter.Addrs()
		for _, local := range addresses {
			if network, ok := local.(*net.IPNet); ok {
				candidates = append(candidates, address{adapter.HardwareAddr.String(), network.IP})
			}
		}
	}
	return selectAddress(candidates, preferredMAC, route)
}

func selectAddress(candidates []address, preferredMAC string, route net.IP) address {
	var best address
	bestScore := -1
	for _, candidate := range candidates {
		if !candidate.ip.IsGlobalUnicast() || candidate.mac == "00:00:00:00:00:00" {
			continue
		}
		score := 0
		if candidate.ip.To4() != nil {
			score++
		}
		if candidate.ip.Equal(route) {
			score += 2
		}
		if strings.EqualFold(candidate.mac, preferredMAC) {
			score += 4
		}
		if score > bestScore {
			best, bestScore = candidate, score
		}
	}
	return best
}
