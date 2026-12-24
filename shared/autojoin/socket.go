package autojoin

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"syscall"
)

type socketMode int

const (
	listenMode socketMode = iota
	queryMode
	replyMode
)

func networkIndex(index int) [4]byte {
	var result [4]byte
	binary.BigEndian.PutUint32(result[:], uint32(index))
	return result
}

func directOnly(raw syscall.RawConn, index int) error {
	var optionErr error
	err := raw.Control(func(handle uintptr) {
		fd := socketFD(handle)
		optionErr = syscall.SetsockoptInet4Addr(fd, syscall.IPPROTO_IP, unicastIF, networkIndex(index))
		if optionErr == nil {
			optionErr = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_TTL, 1)
		}
	})
	if err != nil {
		return err
	}
	return optionErr
}

func configureUDP(conn *net.UDPConn, index int, mode socketMode) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	if mode == replyMode {
		return directOnly(raw, index)
	}
	var optionErr error
	err = raw.Control(func(handle uintptr) {
		fd := socketFD(handle)
		optionErr = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, packetInfo, 1)
		if optionErr == nil && mode == queryMode {
			optionErr = setMulticast(fd, index)
			if optionErr == nil {
				optionErr = syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 1)
			}
		}
	})
	if err != nil {
		return err
	}
	return optionErr
}

func (lan link) socket(mode socketMode) (*net.UDPConn, error) {
	var conn *net.UDPConn
	var err error
	if mode == listenMode {
		iface, lookupErr := net.InterfaceByIndex(lan.index)
		if lookupErr != nil {
			return nil, lookupErr
		}
		conn, err = net.ListenMulticastUDP("udp4", iface, net.UDPAddrFromAddrPort(group))
	} else {
		conn, err = net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(lan.prefix.Addr(), 0)))
	}
	if err != nil {
		return nil, err
	}
	if err = configureUDP(conn, lan.index, mode); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func validPacketFlags(flags int, dest netip.Addr) bool {
	return flags == 0 || flags == multicastFlag && dest == group.Addr()
}

func readPacket(conn *net.UDPConn, index int, dest netip.Addr) ([]byte, netip.AddrPort, error) {
	var packet [packetSize + 1]byte
	var control [128]byte
	size, used, flags, source, err := conn.ReadMsgUDPAddrPort(packet[:], control[:])
	if errors.Is(err, tooLarge) {
		return nil, netip.AddrPort{}, nil
	}
	if err != nil {
		return nil, netip.AddrPort{}, err
	}
	if size != packetSize || !validPacketFlags(flags, dest) || !matchesPacket(control[:used], index, dest) {
		return nil, netip.AddrPort{}, err
	}
	return packet[:size], source, err
}
