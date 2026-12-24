package inventory

import (
	"net"
	"runtime"
	"testing"
	"time"

	"clouddesktop/shared/fleet"
)

func TestSampleLiveSystem(t *testing.T) {
	var sampler Sampler
	info, metrics := sampler.Sample(t.Context(), "http://127.0.0.1", "")
	if info.OS != runtime.GOOS || info.Hostname == "" || info.Version == "" || info.AgentVersion == "" || info.Cores < 1 || info.CPU == "" || info.MemoryBytes == 0 || info.DiskBytes == 0 {
		t.Fatal("missing live host, CPU, memory or system disk inventory")
	}
	if metrics.UptimeSeconds == 0 || metrics.MemoryPercent <= 0 || metrics.MemoryPercent > 100 || metrics.CPUPercent < 0 || metrics.CPUPercent > 100 || metrics.DiskPercent <= 0 || metrics.DiskPercent > 100 || metrics.DiskFreeBytes > info.DiskBytes {
		t.Fatalf("invalid live metrics: %+v", metrics)
	}
	if metrics.RXBytesPerSec != 0 || metrics.TXBytesPerSec != 0 {
		t.Fatal("first sample must not report lifetime totals as rates")
	}
}

func TestNetworkRateHandlesCounterResetAndZeroTime(t *testing.T) {
	for _, test := range []struct {
		before, after uint64
		elapsed       time.Duration
		want          uint64
	}{{0, 20, 2 * time.Second, 10}, {10, 20, time.Second / 2, 20}, {20, 10, time.Second, 0}, {10, 20, 0, 0}} {
		if got := rate(test.before, test.after, test.elapsed); got != test.want {
			t.Errorf("rate=%d want=%d", got, test.want)
		}
	}
}

func TestSelectAddressPairsIPAndMAC(t *testing.T) {
	addresses := []address{
		{"02:00:00:00:00:01", net.ParseIP("169.254.0.1")},
		{"02:00:00:00:00:02", net.ParseIP("2001:db8::1")},
		{"02:00:00:00:00:03", net.ParseIP("192.0.2.1")},
		{"02:00:00:00:00:04", net.ParseIP("192.0.2.2")},
	}
	for _, test := range []struct {
		mac, route string
		want       int
	}{{"", "", 2}, {"", "192.0.2.2", 3}, {addresses[1].mac, "192.0.2.2", 1}} {
		got := selectAddress(addresses, test.mac, net.ParseIP(test.route))
		if got.mac != addresses[test.want].mac || !got.ip.Equal(addresses[test.want].ip) {
			t.Error("wrong adapter selected")
		}
	}
}

func TestDeviceTypeClassification(t *testing.T) {
	for _, test := range []struct {
		board, cpu, gpu string
		want            string
	}{
		{"VMware Virtual Platform", "Intel Xeon", "VMware SVGA", "虚拟机"},
		{"ASUS PRIME B650", "AMD Ryzen", "Radeon", "物理机"},
		{"", "", "", ""},
	} {
		if got := classifyDeviceType(fleet.Inventory{Board: test.board, CPU: test.cpu, GPU: test.gpu}); got != test.want {
			t.Errorf("%q/%q/%q: got %q want %q", test.board, test.cpu, test.gpu, got, test.want)
		}
	}
}

func TestIPModeParsing(t *testing.T) {
	if got := parseInterfacesIPMode("eth0", "auto lo\niface eth0 inet dhcp\n"); got != "自动" {
		t.Fatal(got)
	}
	if got := parseInterfacesIPMode("eth0", "iface eth0 inet static\n  address 192.0.2.10\n"); got != "手动" {
		t.Fatal(got)
	}
	if got := parseInterfacesIPMode("eth1", "iface eth0 inet dhcp\n"); got != "" {
		t.Fatal(got)
	}
	nm := "[connection]\ninterface-name=eth0\n[ipv4]\nmethod=auto\n"
	if got := parseNetworkManagerIPMode("eth0", nm); got != "自动" {
		t.Fatal(got)
	}
	if got := parseNetworkManagerIPMode("eth1", nm); got != "" {
		t.Fatal(got)
	}
	nm = "[connection]\ninterface-name=eth0\n[ipv4]\nmethod=manual\n"
	if got := parseNetworkManagerIPMode("eth0", nm); got != "手动" {
		t.Fatal(got)
	}
}
