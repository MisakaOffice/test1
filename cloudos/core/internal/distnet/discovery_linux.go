package distnet

import "syscall"

type socketFD = int

var multicastListenAddress = discoveryGroup.String()

func restrictMembership(fd socketFD) error {
	const multicastAll = 49
	return syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, multicastAll, 0)
}
