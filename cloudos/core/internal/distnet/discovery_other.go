//go:build !linux && !windows

package distnet

import (
	"errors"
	"net"
	"net/netip"
)

var errDiscoveryUnsupported = errors.New("distnet: discovery is supported on Linux and Windows")

func joinDiscovery(netip.Addr) (*net.UDPConn, error) { return nil, errDiscoveryUnsupported }

func discoverySender(*net.UDPConn, netip.Addr) error { return errDiscoveryUnsupported }
