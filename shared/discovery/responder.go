package discovery

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"time"
)

func selectLAN(iface net.Interface, addresses []net.Addr) (netip.Prefix, error) {
	var selected netip.Prefix
	for _, address := range addresses {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil || !prefix.Addr().Is4() {
			continue
		}
		if selected.IsValid() {
			return netip.Prefix{}, errInterface
		}
		selected = prefix
	}
	if !assignedTo(iface, addresses, selected) {
		return netip.Prefix{}, errInterface
	}
	return selected, nil
}

func selectedLAN(name string) (*net.Interface, netip.Prefix, error) {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	addresses, err := iface.Addrs()
	if err != nil {
		return nil, netip.Prefix{}, err
	}
	prefix, err := selectLAN(*iface, addresses)
	return iface, prefix, err
}

func ServeGuestool(ctx context.Context, name string) error {
	if ctx.Err() != nil {
		return nil
	}
	if name == "" {
		return errInterface
	}
	iface, prefix, err := selectedLAN(name)
	if err != nil {
		return err
	}
	reply, err := localSocket(iface.Index, prefix.Addr(), false)
	if err != nil {
		return err
	}
	defer reply.Close()
	listener, err := net.ListenMulticastUDP("udp4", iface, net.UDPAddrFromAddrPort(group))
	if err != nil {
		return err
	}
	defer listener.Close()
	if err := configure(listener, 0, false); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	check := func() error {
		current, network, err := selectedLAN(name)
		if err != nil || current.Index != iface.Index || network != prefix {
			return errInterface
		}
		return listener.SetReadDeadline(time.Now().Add(30 * time.Second))
	}
	read := reader(listener, iface.Index, group.Addr())
	for ctx.Err() == nil {
		if err := check(); err != nil {
			return err
		}
		err := respond(ctx, prefix, read, func(packet []byte, source netip.AddrPort) error {
			if err := check(); err != nil {
				return err
			}
			if err := reply.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				return err
			}
			_, _ = reply.WriteToUDPAddrPort(packet, source)
			return nil
		})
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
	}
	return nil
}

func respond(ctx context.Context, prefix netip.Prefix, read readPacket, send func([]byte, netip.AddrPort) error) error {
	var limiter rateLimit
	for ctx.Err() == nil {
		packet, source, err := read()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if response := limiter.reply(packet, source, prefix, time.Now()); response != nil {
			if err := send(response, source); err != nil {
				return err
			}
		}
	}
	return nil
}
