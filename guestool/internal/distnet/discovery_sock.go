//go:build linux || windows

package distnet

import (
	"context"
	"net"
	"net/netip"
	"syscall"
)

func joinDiscovery(ip netip.Addr) (*net.UDPConn, error) {
	config := net.ListenConfig{Control: func(_ string, _ string, conn syscall.RawConn) error {
		return controlSocket(conn, func(fd socketFD) error {
			return syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		})
	}}
	packet, err := config.ListenPacket(context.Background(), "udp4", multicastListenAddress)
	if err != nil {
		return nil, err
	}
	conn := packet.(*net.UDPConn)
	err = withUDPConn(conn, func(fd socketFD) error {
		if err := restrictMembership(fd); err != nil {
			return err
		}
		membership := syscall.IPMreq{Multiaddr: discoveryGroup.Addr().As4(), Interface: ip.As4()}
		return syscall.SetsockoptIPMreq(fd, syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP, &membership)
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func discoverySender(conn *net.UDPConn, ip netip.Addr) error {
	return withUDPConn(conn, func(fd socketFD) error {
		if err := syscall.SetsockoptInet4Addr(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, ip.As4()); err != nil {
			return err
		}
		if err := syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 1); err != nil {
			return err
		}
		return syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 1)
	})
}

func withUDPConn(conn *net.UDPConn, action func(socketFD) error) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	return controlSocket(raw, action)
}

func controlSocket(raw syscall.RawConn, action func(socketFD) error) error {
	var result error
	if err := raw.Control(func(fd uintptr) { result = action(socketFD(fd)) }); err != nil {
		return err
	}
	return result
}
