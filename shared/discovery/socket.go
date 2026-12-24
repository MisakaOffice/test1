package discovery

import (
	"encoding/binary"
	"net"
	"net/netip"
	"syscall"
)

func localSocket(index int, ip netip.Addr, multicast bool) (*net.UDPConn, error) {
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, 0)))
	if err != nil {
		return nil, err
	}
	if err := configure(conn, index, multicast); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func configure(conn *net.UDPConn, index int, multicast bool) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var optionErr error
	err = raw.Control(func(rawFD uintptr) {
		fd := socketFD(rawFD)
		optionErr = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, packetInfo, 1)
		if optionErr != nil || index == 0 {
			return
		}
		if multicast {
			optionErr = multicastInterface(fd, index)
			if optionErr == nil {
				optionErr = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 1)
			}
		} else {
			optionErr = syscall.SetsockoptInet4Addr(fd, syscall.IPPROTO_IP, unicastInterface, indexBytes(index))
			if optionErr == nil {
				optionErr = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_TTL, 1)
			}
		}
	})
	if err != nil {
		return err
	}
	return optionErr
}

func indexBytes(index int) [4]byte {
	var value [4]byte
	binary.BigEndian.PutUint32(value[:], uint32(index))
	return value
}

func reader(conn *net.UDPConn, index int, destination netip.Addr) readPacket {
	var data [65535]byte
	var control [128]byte
	return func() ([]byte, netip.AddrPort, error) {
		length, size, _, source, err := conn.ReadMsgUDPAddrPort(data[:], control[:])
		if err != nil {
			return nil, netip.AddrPort{}, err
		}
		if length > querySize || !matches(control[:size], index, destination) {
			return nil, netip.AddrPort{}, nil
		}
		return data[:length], source, nil
	}
}
