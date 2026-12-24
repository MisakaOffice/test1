package netboot

import (
	"bytes"
	"net/netip"
	"testing"
)

var testLink = Link{Index: 12, Name: "test", Prefix: netip.MustParsePrefix("192.168.12.5/24")}

func requestPXE(kind, architecture byte) []byte {
	packet := make([]byte, 240)
	copy(packet, []byte{1, 1, 6, 0, 17, 12, 49, 21})
	copy(packet[28:], []byte{2, 3, 4, 5, 6, 7})
	copy(packet[236:], []byte{99, 130, 83, 99})
	packet = append(packet, 53, 1, kind, 93, 2, 0, architecture, 60, 9)
	return append(packet, "PXEClient"...)
}

func TestProxyNeverLeases(t *testing.T) {
	client := netip.MustParseAddrPort("0.0.0.0:68")
	for arch, file := range map[byte]string{0: "undionly.kpxe", 7: "ipxe.efi", 9: "ipxe.efi"} {
		packet := append(requestPXE(1, arch), 255)
		response := testLink.answer(packet, client, 12, false)
		if len(response.data) < 300 || !bytes.Equal(response.data[16:20], make([]byte, 4)) || !bytes.Equal(response.data[4:8], packet[4:8]) || !bytes.HasPrefix(response.data[108:], []byte(file)) || response.dest.String() != "255.255.255.255:68" {
			t.Fatal(response)
		}
		options := parseOptions(response.data[240:])
		if !bytes.Equal(options[53], []byte{2}) || options[51] != nil || options[1] != nil || options[3] != nil || options[6] != nil {
			t.Fatal(options)
		}
	}
}

func TestDirectIPXEBootURL(t *testing.T) {
	check := func(response proxyResponse, mac string) {
		t.Helper()
		if len(response.data) < 240 {
			t.Fatal("missing iPXE response")
		}
		want := "http://192.168.12.5:9844/boot.ipxe?mac=" + mac
		file := string(bytes.TrimRight(response.data[108:236], "\x00"))
		option := string(parseOptions(response.data[240:])[67])
		if file != want || option != want || response.mac != mac {
			t.Errorf("file=%q option67=%q reported MAC=%q, want %q", file, option, response.mac, want)
		}
	}
	discover := append(requestPXE(1, 0), 175, 0, 255)
	check(testLink.answer(discover, netip.MustParseAddrPort("0.0.0.0:68"), 12, false), "02:03:04:05:06:07")

	packet := append(requestPXE(3, 9), 77, 4, 'i', 'P', 'X', 'E', 255)
	copy(packet[28:34], []byte{0x52, 0x54, 0, 0xab, 0xcd, 0xef})
	peer := netip.MustParseAddrPort("192.168.12.19:68")
	copy(packet[12:], peer.Addr().AsSlice())
	ack := testLink.answer(packet, peer, 12, true)
	check(ack, "52:54:00:ab:cd:ef")
	if ack.dest != peer || !bytes.Equal(parseOptions(ack.data[240:])[53], []byte{5}) {
		t.Fatal(ack)
	}
}

func TestRejectOtherTraffic(t *testing.T) {
	packet := append(requestPXE(1, 9), 255)
	client := netip.MustParseAddrPort("0.0.0.0:68")
	for index, invalid := range [][]byte{packet[:239], packet[:250], append(requestPXE(3, 9), 255), append(requestPXE(1, 11), 255), append(requestPXE(1, 9), 53, 1, 1, 255), bytes.ReplaceAll(packet, []byte("PXEClient"), []byte("something"))} {
		if testLink.answer(invalid, client, 12, false).data != nil {
			t.Fatal(index)
		}
	}
	if testLink.answer(packet, client, 13, false).data != nil || testLink.answer(packet, netip.MustParseAddrPort("192.168.13.9:68"), 12, false).data != nil {
		t.Fatal("interface not isolated")
	}
	packet[24] = 10
	if testLink.answer(packet, client, 12, false).data != nil {
		t.Fatal("relay")
	}
}
