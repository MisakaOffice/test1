package autojoin

import (
	"encoding/binary"
	"net/netip"
	"syscall"
)

type socketFD = int

const packetInfo = syscall.IP_PKTINFO
const multicastFlag = 0
const tooLarge = syscall.EMSGSIZE
const unicastIF = 50

func setMulticast(fd socketFD, index int) error {
	return syscall.SetsockoptIPMreqn(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, &syscall.IPMreqn{Ifindex: int32(index)})
}

func matchesPacket(control []byte, index int, destination netip.Addr) bool {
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
