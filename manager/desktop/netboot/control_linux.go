package netboot

import (
	"golang.org/x/net/ipv4"
	"net"
)

func enableInfo(conn *net.UDPConn) error {
	return ipv4.NewPacketConn(conn).SetControlMessage(ipv4.FlagInterface, true)
}

func packetInterface(control []byte) int {
	var message ipv4.ControlMessage
	if message.Parse(control) != nil {
		return 0
	}
	return message.IfIndex
}

func (link Link) outputControl() []byte {
	return (&ipv4.ControlMessage{IfIndex: link.Index, Src: net.IP(link.Prefix.Addr().AsSlice())}).Marshal()
}
