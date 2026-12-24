package autojoin

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"
)

func links() []link {
	var result []link
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			prefix, err := netip.ParsePrefix(address.String())
			if err == nil && eligible(iface, prefix) {
				result = append(result, link{iface.Index, prefix})
			}
		}
	}
	return result
}

func (lan link) query(ctx context.Context, expected string) []candidate {
	conn, err := lan.socket(queryMode)
	if err != nil {
		return nil
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if ctx.Err() != nil || conn.SetDeadline(time.Now().Add(800*time.Millisecond)) != nil {
		return nil
	}
	query := newQuery()
	if _, err = conn.WriteToUDPAddrPort(query, group); err != nil {
		return nil
	}
	var found []candidate
	for ctx.Err() == nil {
		packet, source, err := readPacket(conn, lan.index, lan.prefix.Addr())
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return found
		}
		if err != nil {
			return nil
		}
		pin := parseReply(query, packet, source, lan.prefix)
		if pin == "" {
			continue
		}
		peer := candidate{lan, source.Addr(), pin}
		found = collect(found, peer, expected)
		if len(found) > 1 && found[0].pin != found[1].pin {
			return found
		}
	}
	return nil
}

func (manager candidate) dialer() *net.Dialer {
	return &net.Dialer{LocalAddr: &net.TCPAddr{IP: manager.prefix.Addr().AsSlice()}, Timeout: 2 * time.Second, Control: func(_, _ string, raw syscall.RawConn) error { return directOnly(raw, manager.index) }}
}

func discover(ctx context.Context, pin string) (candidate, error) {
	if err := ctx.Err(); err != nil {
		return candidate{}, err
	}
	if pin != "" && !validPin(pin) {
		return candidate{}, errPin
	}
	interfaces := links()
	results := make(chan []candidate, len(interfaces))
	for _, lan := range interfaces {
		go func() { results <- lan.query(ctx, pin) }()
	}
	var peers []candidate
	for range interfaces {
		peers = append(peers, (<-results)...)
	}
	if err := ctx.Err(); err != nil {
		return candidate{}, err
	}
	managers, err := selectManagers(peers, pin)
	if err != nil {
		return candidate{}, err
	}
	check, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	current := links()
	for _, manager := range managers {
		if !slices.Contains(current, manager.link) || check.Err() != nil {
			continue
		}
		dialer := tls.Dialer{NetDialer: manager.dialer(), Config: pinnedTLS(manager.pin)}
		conn, err := dialer.DialContext(check, "tcp4", manager.address.String()+":9845")
		if err == nil {
			conn.Close()
			return manager, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return candidate{}, err
	}
	return candidate{}, errDiscovery
}

func Serve(ctx context.Context, pin string) error {
	if !validPin(pin) {
		return errPin
	}
	supervise(ctx, 3*time.Second, links, func(ctx context.Context, lan link) { lan.serve(ctx, pin) })
	return nil
}

func supervise(ctx context.Context, interval time.Duration, list func() []link, serve func(context.Context, link)) {
	type worker struct {
		cancel context.CancelFunc
		done   chan struct{}
	}
	active := map[link]worker{}
	var workers sync.WaitGroup
	defer workers.Wait()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		current := list()
		for lan, worker := range active {
			select {
			case <-worker.done:
			default:
				if slices.Contains(current, lan) {
					continue
				}
			}
			worker.cancel()
			delete(active, lan)
		}
		for _, lan := range current {
			if _, ok := active[lan]; ok || ctx.Err() != nil {
				continue
			}
			child, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			active[lan] = worker{cancel, done}
			workers.Go(func() { defer close(done); defer cancel(); serve(child, lan) })
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (lan link) serve(ctx context.Context, pin string) {
	listener, err := lan.socket(listenMode)
	if err != nil {
		return
	}
	defer listener.Close()
	reply, err := lan.socket(replyMode)
	if err != nil {
		return
	}
	defer reply.Close()
	stop := context.AfterFunc(ctx, func() { listener.Close(); reply.Close() })
	defer stop()
	var limit replyLimit
	for ctx.Err() == nil {
		query, source, err := readPacket(listener, lan.index, group.Addr())
		if err != nil {
			return
		}
		answer := respond(query, source, lan.prefix, pin)
		if answer == nil || !limit.allow(source.Addr(), time.Now()) {
			continue
		}
		if !slices.Contains(links(), lan) {
			return
		}
		if reply.SetWriteDeadline(time.Now().Add(100*time.Millisecond)) != nil {
			return
		}
		_, _ = reply.WriteToUDPAddrPort(answer, source)
	}
}
