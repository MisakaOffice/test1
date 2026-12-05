package distnet

import (
	"net/netip"
	"syscall"
)

type socketFD = syscall.Handle

const connectionRefused = syscall.Errno(10061)

var multicastListenAddress = netip.AddrPortFrom(netip.IPv4Unspecified(), discoveryGroup.Port()).String()

func restrictMembership(socketFD) error { return nil }
