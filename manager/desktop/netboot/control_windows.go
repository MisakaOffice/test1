package netboot

import (
	"encoding/binary"
	"golang.org/x/sys/windows"
	"net"
)

func enableInfo(conn *net.UDPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var issue error
	if err = raw.Control(func(fd uintptr) {
		issue = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, windows.IP_PKTINFO, 1)
	}); err != nil {
		return err
	}
	return issue
}

func packetInterface(control []byte) int {
	if len(control) < 24 || binary.LittleEndian.Uint64(control) != 24 || binary.LittleEndian.Uint32(control[8:]) != windows.IPPROTO_IP || binary.LittleEndian.Uint32(control[12:]) != windows.IP_PKTINFO {
		return 0
	}
	return int(binary.LittleEndian.Uint32(control[20:]))
}

func (link Link) outputControl() []byte {
	control := make([]byte, 24)
	binary.LittleEndian.PutUint64(control, 24)
	binary.LittleEndian.PutUint32(control[12:], windows.IP_PKTINFO)
	copy(control[16:], link.Prefix.Addr().AsSlice())
	binary.LittleEndian.PutUint32(control[20:], uint32(link.Index))
	return control
}
