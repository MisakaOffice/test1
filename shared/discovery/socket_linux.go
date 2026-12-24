package discovery

import (
	"encoding/binary"
	"net/netip"
	"syscall"
)

type socketFD = int

const packetInfo = syscall.IP_PKTINFO
const unicastInterface = 50

func multicastInterface(fd socketFD, index int) error {
	return syscall.SetsockoptIPMreqn(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, &syscall.IPMreqn{Ifindex: int32(index)})
}

func matches(control []byte, index int, destination netip.Addr) bool {
	messages, err := syscall.ParseSocketControlMessage(control)
	if err != nil {
		return false
	}
	for _, message := range messages {
		if message.Header.Level == syscall.IPPROTO_IP && message.Header.Type == packetInfo && len(message.Data) == syscall.SizeofInet4Pktinfo {
			return binary.NativeEndian.Uint32(message.Data) == uint32(index) && [4]byte(message.Data[8:]) == destination.As4()
		}
	}
	return false
}
