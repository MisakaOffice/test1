package discovery

import (
	"encoding/binary"
	"net/netip"
	"strconv"
	"syscall"
)

type socketFD = syscall.Handle

const packetInfo = 19
const unicastInterface = 31

func multicastInterface(fd socketFD, index int) error {
	return syscall.SetsockoptInet4Addr(fd, syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, indexBytes(index))
}

func matches(control []byte, index int, destination netip.Addr) bool {
	const word = strconv.IntSize / 8
	const header = word + 8
	if len(control) < header+8 || binary.LittleEndian.Uint32(control) != header+8 ||
		binary.LittleEndian.Uint32(control[word:]) != syscall.IPPROTO_IP || binary.LittleEndian.Uint32(control[word+4:]) != packetInfo {
		return false
	}
	return [4]byte(control[header:]) == destination.As4() && binary.LittleEndian.Uint32(control[header+4:]) == uint32(index)
}
