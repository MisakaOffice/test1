package netboot

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"
)

func tftpLoopback(test *testing.T, address string) *net.UDPConn {
	test.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(address)})
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { conn.Close() })
	if conn.LocalAddr().(*net.UDPAddr).Port < 1024 {
		test.Fatal("expected ephemeral high port")
	}
	return conn
}

func startTestTFTP(test *testing.T, files map[string][]byte, report func(string, string)) (netip.AddrPort, func()) {
	test.Helper()
	conn := tftpLoopback(test, "127.0.0.1")
	ctx, cancel := context.WithCancel(test.Context())
	done := make(chan error, 1)
	go func() {
		done <- serveTFTP(ctx, conn, netip.MustParsePrefix("127.0.0.1/32"), files, report)
	}()
	stop := func() {
		cancel()
		conn.Close()
		select {
		case err := <-done:
			if err != nil {
				test.Fatal(err)
			}
		case <-time.After(time.Second):
			test.Fatal("transfer workers did not stop")
		}
	}
	test.Cleanup(stop)
	return conn.LocalAddr().(*net.UDPAddr).AddrPort(), cancel
}

func sendTFTPTest(test *testing.T, conn *net.UDPConn, target netip.AddrPort, data string) {
	test.Helper()
	if !target.Addr().IsLoopback() || target.Port() < 1024 {
		test.Fatal("not a loopback high port")
	}
	if _, err := conn.WriteToUDPAddrPort([]byte(data), target); err != nil {
		test.Fatal(err)
	}
}

func receiveTFTPTest(test *testing.T, conn *net.UDPConn) ([]byte, netip.AddrPort) {
	test.Helper()
	buffer := make([]byte, 2048)
	conn.SetReadDeadline(time.Now().Add(2500 * time.Millisecond))
	size, peer, err := conn.ReadFromUDPAddrPort(buffer)
	if err != nil {
		test.Fatal(err)
	}
	return buffer[:size], peer
}

func TestTFTPDefaultBlocksAndFinalAck(test *testing.T) {
	data := bytes.Repeat([]byte{91}, 512)
	reports := make(chan string, 8)
	server, _ := startTestTFTP(test, map[string][]byte{"ipxe.efi": data}, func(ip, stage string) { reports <- ip + " " + stage })
	client := tftpLoopback(test, "127.0.0.1")
	sendTFTPTest(test, client, server, "\x00\x01ipxe.efi\x00OcTeT\x00unknown\x00value\x00")
	first, peer := receiveTFTPTest(test, client)
	if peer == server || peer.Addr() != server.Addr() || !bytes.Equal(first, append([]byte{0, 3, 0, 1}, data...)) {
		test.Fatal("invalid first block or transfer address")
	}
	sendTFTPTest(test, client, peer, "\x00\x04\x00\x01")
	last, source := receiveTFTPTest(test, client)
	if source != peer || !bytes.Equal(last, []byte{0, 3, 0, 2}) {
		test.Fatal("missing empty final block")
	}
	sendTFTPTest(test, client, peer, "\x00\x04\x00\x02")
	select {
	case report := <-reports:
		if !strings.HasPrefix(report, "127.0.0.1 ") || !strings.Contains(report, "ipxe.efi") {
			test.Fatal(report)
		}
	case <-time.After(time.Second):
		test.Fatal("missing transfer report")
	}
}

func TestTFTPOptionsRetryAndWrongAck(test *testing.T) {
	server, _ := startTestTFTP(test, map[string][]byte{"undionly.kpxe": []byte("123456789")}, nil)
	client := tftpLoopback(test, "127.0.0.1")
	sendTFTPTest(test, client, server, "\x00\x01undionly.kpxe\x00octet\x00BLKSIZE\x008\x00tsize\x000\x00timeout\x001\x00")
	options, peer := receiveTFTPTest(test, client)
	if string(options) != "\x00\x06blksize\x008\x00tsize\x009\x00timeout\x001\x00" {
		test.Fatalf("OACK = %q", options)
	}
	sendTFTPTest(test, client, peer, "\x00\x04\x00\x01")
	retry, source := receiveTFTPTest(test, client)
	if source != peer || !bytes.Equal(retry, options) {
		test.Fatal("wrong ACK advanced transfer or retry changed")
	}
	sendTFTPTest(test, client, peer, "\x00\x04\x00\x00")
	first, _ := receiveTFTPTest(test, client)
	if string(first) != "\x00\x03\x00\x0112345678" {
		test.Fatalf("DATA 1 = %q", first)
	}
	sendTFTPTest(test, client, peer, "\x00\x04\x00\x01")
	last, _ := receiveTFTPTest(test, client)
	if string(last) != "\x00\x03\x00\x029" {
		test.Fatalf("DATA 2 = %q", last)
	}
	sendTFTPTest(test, client, peer, "\x00\x04\x00\x02")
}

func TestTFTPRejectsWritesPathsAndBadPackets(test *testing.T) {
	server, _ := startTestTFTP(test, map[string][]byte{"ipxe.efi": {}, "../ipxe.efi": {}, `..\ipxe.efi`: {}, "/ipxe.efi": {}}, nil)
	client := tftpLoopback(test, "127.0.0.1")
	for _, request := range []string{
		"\x00\x02ipxe.efi\x00octet\x00", "\x00\x01../ipxe.efi\x00octet\x00", "\x00\x01..\\ipxe.efi\x00octet\x00",
		"\x00\x01/ipxe.efi\x00octet\x00", "\x00\x01missing\x00octet\x00", "\x00\x01ipxe.efi\x00netascii\x00",
		"\x00\x01ipxe.efi\x00octet", "\x00\x01ipxe.efi\x00octet\x00tsize\x001\x00", "\x00\x01ipxe.efi\x00octet\x00blksize\x007\x00",
		"\x00\x01ipxe.efi\x00octet\x00timeout\x000\x00", "\x00\x01ipxe.efi\x00octet\x00blksize\x00",
		"\x00\x01ipxe.efi\x00octet\x00blksize\x008\x00BLKSIZE\x0016\x00",
	} {
		sendTFTPTest(test, client, server, request)
		reply, _ := receiveTFTPTest(test, client)
		if len(reply) < 5 || binary.BigEndian.Uint16(reply) != 5 || reply[len(reply)-1] != 0 {
			test.Fatalf("expected ERROR for %q, got %q", request, reply)
		}
	}
}

func TestTFTPSubnetAndConcurrency(test *testing.T) {
	server, cancel := startTestTFTP(test, map[string][]byte{"ipxe.efi": {}}, nil)
	const request = "\x00\x01ipxe.efi\x00octet\x00timeout\x00255\x00"
	outside := tftpLoopback(test, "127.0.0.2")
	sendTFTPTest(test, outside, server, request)
	outside.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := outside.ReadFromUDPAddrPort(make([]byte, 64)); !errors.Is(err, os.ErrDeadlineExceeded) {
		test.Fatalf("responded outside subnet: %v", err)
	}
	for index := 0; index <= tftpMaxTransfers; index++ {
		client := tftpLoopback(test, "127.0.0.1")
		sendTFTPTest(test, client, server, request)
		reply, _ := receiveTFTPTest(test, client)
		if index < tftpMaxTransfers && binary.BigEndian.Uint16(reply) != 6 || index == tftpMaxTransfers && binary.BigEndian.Uint16(reply) != 5 {
			test.Fatalf("unexpected response at capacity %d: %q", index, reply)
		}
	}
	cancel()
}

func TestTFTPStopDuringTransfer(test *testing.T) {
	for _, mode := range []string{"cancel", "close", "cancel-and-close"} {
		test.Run(mode, func(test *testing.T) {
			conn := tftpLoopback(test, "127.0.0.1")
			client := tftpLoopback(test, "127.0.0.1")
			ctx, cancel := context.WithCancel(test.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- serveTFTP(ctx, conn, netip.MustParsePrefix("127.0.0.1/8"), map[string][]byte{"ipxe.efi": {}}, nil)
			}()
			sendTFTPTest(test, client, conn.LocalAddr().(*net.UDPAddr).AddrPort(), "\x00\x01ipxe.efi\x00octet\x00timeout\x00255\x00blksize\x0065464\x00")
			options, peer := receiveTFTPTest(test, client)
			if string(options) != "\x00\x06timeout\x00255\x00blksize\x001468\x00" {
				test.Fatalf("unexpected OACK: %q", options)
			}
			if mode != "close" {
				cancel()
			}
			if mode != "cancel" {
				conn.Close()
			}
			select {
			case err := <-done:
				if err != nil {
					test.Fatal(err)
				}
			case <-time.After(time.Second):
				test.Fatal("stalled waiting for ACK")
			}
			rebound, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(peer))
			if err != nil {
				test.Fatalf("transfer socket still active: %v", err)
			}
			rebound.Close()
		})
	}
}
