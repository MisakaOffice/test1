package cloudfleet

import (
	"net"
	"testing"
)

func TestHasGlobalIPv4(t *testing.T) {
	makeAddress := func(value string) net.Addr {
		_, network, err := net.ParseCIDR(value)
		if err != nil {
			t.Fatal(err)
		}
		return network
	}
	for _, test := range []struct {
		value string
		want  bool
	}{
		{"192.168.203.145/24", true},
		{"10.0.0.2/8", true},
		{"127.0.0.1/8", false},
		{"169.254.10.20/16", false},
		{"2001:db8::1/64", false},
	} {
		if got := hasGlobalIPv4([]net.Addr{makeAddress(test.value)}); got != test.want {
			t.Fatalf("hasGlobalIPv4(%s) = %v, want %v", test.value, got, test.want)
		}
	}
}

func TestEthernetCandidates(t *testing.T) {
	mac, _ := net.ParseMAC("00:0c:29:f7:36:4e")
	loopbackMAC, _ := net.ParseMAC("00:00:00:00:00:00")
	devices := []net.Interface{
		{Index: 1, Name: "lo", HardwareAddr: loopbackMAC, Flags: net.FlagUp | net.FlagLoopback},
		{Index: 2, Name: "tun0", HardwareAddr: mac, Flags: net.FlagUp | net.FlagPointToPoint},
		{Index: 3, Name: "enp0s19", HardwareAddr: mac, Flags: net.FlagUp},
	}
	candidates := ethernetCandidates(devices)
	if len(candidates) != 1 || candidates[0].Name != "enp0s19" {
		t.Fatalf("unexpected candidates: %+v", candidates)
	}
}

func TestIPModeParsing(t *testing.T) {
	if got := parseInterfaceIPMode("eth0", "auto lo\niface eth0 inet dhcp\n"); got != "自动" {
		t.Fatal(got)
	}
	if got := parseInterfaceIPMode("eth0", "iface eth0 inet static\n"); got != "手动" {
		t.Fatal(got)
	}
	if got := parseInterfaceIPMode("eth1", "iface eth0 inet dhcp\n"); got != "" {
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
