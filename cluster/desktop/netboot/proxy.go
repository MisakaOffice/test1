package netboot

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"time"
)

type Link struct {
	Index  int
	Name   string
	Prefix netip.Prefix
}

func (link Link) String() string {
	return fmt.Sprintf("%s  ·  %s  ·  %s", link.Name, link.Prefix.Addr(), link.Prefix.Masked())
}

func Links() ([]Link, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var links []Link
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagBroadcast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			prefix, err := netip.ParsePrefix(address.String())
			if err == nil && prefix.Addr().Is4() && prefix.Addr().IsGlobalUnicast() && prefix.Bits() > 0 && prefix.Bits() <= 30 {
				links = append(links, Link{iface.Index, iface.Name, prefix})
			}
		}
	}
	return links, nil
}

func (link Link) available() bool {
	links, err := Links()
	return err == nil && slices.Contains(links, link)
}

func (link Link) allows(ip netip.Addr) bool {
	if !ip.Is4() || !link.Prefix.Contains(ip) || ip == link.Prefix.Addr() || ip == link.Prefix.Masked().Addr() {
		return false
	}
	value := ip.As4()
	mask := uint32(1)<<(32-link.Prefix.Bits()) - 1
	return binary.BigEndian.Uint32(value[:])&mask != mask
}

type proxyResponse struct {
	data []byte
	dest netip.AddrPort
	mac  string
}

func parseOptions(raw []byte) map[byte][]byte {
	options := make(map[byte][]byte)
	for len(raw) > 0 {
		code := raw[0]
		raw = raw[1:]
		if code == 255 {
			return options
		}
		if code == 0 {
			continue
		}
		if len(raw) < 1 || int(raw[0]) >= len(raw) || options[code] != nil {
			return nil
		}
		next := 1 + int(raw[0])
		options[code] = raw[1:next]
		raw = raw[next:]
	}
	return nil
}

func (link Link) baseURL() string { return "http://" + link.Prefix.Addr().String() + ":9844" }

func (link Link) answer(packet []byte, peer netip.AddrPort, index int, proxyPort bool) proxyResponse {
	if index != link.Index || len(packet) < 244 || len(packet) > 1500 || string(packet[:4]) != "\x01\x01\x06\x00" || string(packet[236:240]) != "\x63\x82\x53\x63" || binary.BigEndian.Uint32(packet[24:]) != 0 || packet[28]&1 != 0 || bytes.Equal(packet[28:34], make([]byte, 6)) {
		return proxyResponse{}
	}
	options := parseOptions(packet[240:])
	if len(options[53]) != 1 || !bytes.HasPrefix(options[60], []byte("PXEClient")) || len(options[93]) < 2 || len(options[93])%2 != 0 {
		return proxyResponse{}
	}
	server := link.Prefix.Addr()
	dest := netip.MustParseAddrPort("255.255.255.255:68")
	kind := byte(2)
	if proxyPort {
		if (options[53][0] != 3 && options[53][0] != 8) || !link.allows(peer.Addr()) || peer.Port() != 68 && peer.Port() < 1024 || (len(options[54]) > 0 && !bytes.Equal(options[54], server.AsSlice())) {
			return proxyResponse{}
		}
		if binary.BigEndian.Uint32(packet[12:]) != 0 && !bytes.Equal(packet[12:16], peer.Addr().AsSlice()) {
			return proxyResponse{}
		}
		dest, kind = peer, 5
	} else if options[53][0] != 1 || peer.Port() != 68 || !peer.Addr().IsUnspecified() && !link.allows(peer.Addr()) {
		return proxyResponse{}
	}
	var file string
	switch binary.BigEndian.Uint16(options[93]) {
	case 0:
		file = "undionly.kpxe"
	case 7, 9:
		file = "ipxe.efi"
	default:
		return proxyResponse{}
	}
	mac := net.HardwareAddr(packet[28:34]).String()
	if options[175] != nil || bytes.Contains(options[77], []byte("iPXE")) {
		file = link.baseURL() + "/boot.ipxe?mac=" + mac
	}
	data := make([]byte, 240, 576)
	copy(data[:16], packet[:16])
	data[0] = 2
	copy(data[20:24], server.AsSlice())
	copy(data[28:34], packet[28:34])
	copy(data[108:], file)
	copy(data[236:], packet[236:240])
	add := func(code byte, value []byte) {
		data = append(data, code, byte(len(value)))
		data = append(data, value...)
	}
	add(53, []byte{kind})
	add(54, server.AsSlice())
	add(60, []byte("PXEClient"))
	add(66, []byte(server.String()))
	add(67, []byte(file))
	if len(options[97]) == 17 {
		add(97, options[97])
	}
	vendor := []byte{6, 1, 8}
	if proxyPort {
		item := parseOptions(options[43])[71]
		if len(item) == 4 {
			vendor = append(vendor, 71, 4)
			vendor = append(vendor, item...)
		}
	}
	add(43, append(vendor, 255))
	data = append(data, 255)
	for len(data) < 300 {
		data = append(data, 0)
	}
	return proxyResponse{data, dest, mac}
}

func (link Link) serveProxy(ctx context.Context, conn *net.UDPConn, proxyPort bool, report func(string, string)) error {
	var packet [65536]byte
	var control [128]byte
	var window time.Time
	var sent int
	for ctx.Err() == nil {
		length, ctl, _, peer, err := conn.ReadMsgUDPAddrPort(packet[:], control[:])
		if err != nil {
			return err
		}
		response := link.answer(packet[:length], peer, packetInterface(control[:ctl]), proxyPort)
		if response.data == nil {
			continue
		}
		if time.Since(window) >= time.Second {
			window = time.Now()
			sent = 0
		}
		if sent >= 256 {
			continue
		}
		sent++
		if _, _, err := conn.WriteMsgUDPAddrPort(response.data, link.outputControl(), response.dest); err != nil {
			return fmt.Errorf("发送 PXE 引导失败：%w", err)
		}
		address := ""
		if !peer.Addr().IsUnspecified() {
			address = peer.Addr().String()
		}
		report(response.mac, address)
	}
	return nil
}
