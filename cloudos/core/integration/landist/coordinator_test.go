package landist

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"clouddesktop/cloudos/core/internal/lanservice"
)

const fixtureIPBase = "127.0.0."

func TestCoordinatorSyntheticOneToThree(t *testing.T) {
	if testing.Short() {
		t.Skip("four-endpoint coordinator exercise disabled in short mode")
	}
	images := fixtureImages(t)
	target, _ := images[4].history.Latest()
	for _, topology := range []string{"p2p", "chain"} {
		t.Run(topology, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			nic := fixtureLoopbackNIC(t)
			checkLoopbackAliases(t, nic)
			port := reserveFixturePort(t)
			sender := coordinator(t, nic, port, 11, makeFixtureBackend(t, images[4]))
			seeds := []int{0, 2, 3}
			services := make([]*lanservice.Service, len(seeds))
			backends := make([]*fixtureBackend, len(seeds))
			originalBases := make([]string, len(seeds))
			commitReached, allowCommit := make(chan int, len(seeds)), make(chan struct{})
			for index, slot := range seeds {
				backend := makeFixtureBackend(t, images[slot])
				if index == 2 {
					data, err := os.ReadFile(backend.local.base)
					if err != nil {
						t.Fatal(err)
					}
					data[4096] ^= 1
					if err := os.WriteFile(backend.local.base, data, 0600); err != nil {
						t.Fatal(err)
					}
					backend.exported.V0.SHA256 = distchunk.Sum(data).String()
				}
				backend.beforeCommit = func(ctx context.Context) error {
					select {
					case commitReached <- index:
					default:
					}
					select {
					case <-allowCommit:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				backends[index] = backend
				originalBases[index] = backend.local.base
				services[index] = coordinator(t, nic, port, 12+index, backend)
				if state := wireCommand(t, ctx, services[index], lancontrol.Request{Verb: "status"}); state.Role != "off" {
					t.Fatalf("receiver %d listening without opting in: %+v", index, state)
				}
				assertFixtureNotListening(t, port, 12+index)
				wireCommand(t, ctx, services[index], lancontrol.Request{Verb: "enter", Role: "receiver", Interface: nic})
			}
			wireCommand(t, ctx, sender, lancontrol.Request{Verb: "enter", Role: "sender", Interface: nic})
			lookup := func() []string {
				ids := make([]string, 0, len(services))
				for index := range services {
					ip := fmt.Sprint(fixtureIPBase, 12+index)
					state := wireCommand(t, ctx, sender, lancontrol.Request{Verb: "lookup", IP: ip})
					match := slices.IndexFunc(state.Peers, func(peer lancontrol.Peer) bool { return peer.IP == ip })
					if match < 0 || state.Peers[match].ID == "" {
						t.Fatalf("lookup of %s returned no selectable peer: %+v", ip, state)
					}
					ids = append(ids, state.Peers[match].ID)
				}
				return ids
			}
			ids := lookup()
			wireCommand(t, ctx, sender, lancontrol.Request{Verb: "send", Peers: ids, Topology: topology})
			for index, service := range services {
				state := waitCoordinator(t, ctx, service, func(state lancontrol.Snapshot) bool { return len(state.Offers) == 1 })
				offer := state.Offers[0]
				wantAction := []string{"full", "delta", "delta"}[index]
				wantBehind := []uint64{0, 2, 1}[index]
				if offer.Revision != 3 || offer.Behind != wantBehind || offer.Action != wantAction || offer.Total <= 0 {
					t.Fatalf("unexpected receiver %d offer: %+v", index, offer)
				}
				backend := backends[index]
				backend.mutex.Lock()
				stageCalls, commits := backend.stageCalls, backend.commits
				backend.mutex.Unlock()
				if stageCalls != 0 || commits != 0 {
					t.Fatalf("receiver %d wrote before consent", index)
				}
				wireCommand(t, ctx, service, lancontrol.Request{Verb: "accept", OfferID: offer.ID})
			}
			atCommit := make(map[int]bool)
			for len(atCommit) < len(seeds) {
				select {
				case index := <-commitReached:
					atCommit[index] = true
				case <-ctx.Done():
					t.Fatalf("receivers reached fixture commit: %v (%v)", atCommit, ctx.Err())
				}
			}
			beforeCommit := wireCommand(t, ctx, sender, lancontrol.Request{Verb: "status"})
			if beforeCommit.Phase == "done" || len(beforeCommit.Peers) != len(seeds) {
				t.Fatalf("unexpected sender state before receipts: %+v", beforeCommit)
			}
			for _, peer := range beforeCommit.Peers {
				if completedPeer(peer) || peer.Phase != "installing" || peer.Total <= 0 || peer.Completed != peer.Total {
					t.Fatalf("sender completed before install receipt: %+v", peer)
				}
				t.Logf("  before receipt %s: %s with %d/%d bytes", peer.IP, peer.Phase, peer.Completed, peer.Total)
			}
			close(allowCommit)
			finished := waitCoordinator(t, ctx, sender, func(state lancontrol.Snapshot) bool {
				return state.Phase == "done" && len(state.Peers) == len(services) &&
					!slices.ContainsFunc(state.Peers, func(peer lancontrol.Peer) bool { return !completedPeer(peer) })
			})
			for index, backend := range backends {
				backend.mutex.Lock()
				receipt, commits := backend.installed, backend.commits
				basePath, childPath, manifest := backend.local.base, backend.local.child, backend.exported
				backend.mutex.Unlock()
				if commits != 1 || !receipt.Bootable || receipt.ReleaseID != target.ID || receipt.Revision != 3 {
					t.Fatalf("receiver %d wrong fixture receipt: %+v; commits=%d", index, receipt, commits)
				}
				if err := checkFixtureImages(basePath, childPath, manifest); err != nil {
					t.Fatal(err)
				}
				if index > 0 && basePath != originalBases[index] {
					t.Fatalf("receiver %d replaced its existing V0 fixture", index)
				}
				peerIndex := slices.IndexFunc(finished.Peers, func(peer lancontrol.Peer) bool { return peer.ID == ids[index] })
				if peerIndex < 0 {
					t.Fatalf("receiver %d missing from final peer evidence", index)
				}
				want := deltaFor(t, images[4], images[seeds[index]]).DownloadBytes
				if peer := finished.Peers[peerIndex]; peer.Total != want || peer.Completed != want {
					t.Fatalf("receiver %d payload: %+v, want %d bytes", index, peer, want)
				}
			}
			t.Logf("synthetic coordinator %s: original release %s; received=%d forwarded=%d retries=%d",
				topology, target.ID, finished.Completed, finished.Forwarded, finished.Retries)
			t.Logf("  127.0.0.11 seed reports aggregate forwardedBytes=%d (not seed-originated payload)", finished.Forwarded)
			for _, peer := range finished.Peers {
				t.Logf("  %s %s: behind=%d payload=%d forwarded=%d retries=%d", peer.IP, peer.Action,
					peer.Behind, peer.Completed, peer.Forwarded, peer.Retries)
			}
			wireCommand(t, ctx, sender, lancontrol.Request{Verb: "leave"})
			wireCommand(t, ctx, sender, lancontrol.Request{Verb: "enter", Role: "sender", Interface: nic})
			wireCommand(t, ctx, sender, lancontrol.Request{Verb: "send", Peers: lookup(), Topology: topology})
			for _, service := range services {
				state := waitCoordinator(t, ctx, service, func(state lancontrol.Snapshot) bool { return len(state.Offers) == 1 })
				offer := state.Offers[0]
				if offer.Action != "up-to-date" || offer.Total != 0 {
					t.Fatalf("already installed release offered nonzero work: %+v", offer)
				}
				wireCommand(t, ctx, service, lancontrol.Request{Verb: "accept", OfferID: offer.ID})
			}
			replayed := waitCoordinator(t, ctx, sender, func(state lancontrol.Snapshot) bool { return state.Phase == "done" })
			if replayed.Total != 0 || replayed.Completed != 0 {
				t.Fatalf("unexpected sync replay payload: %+v", replayed)
			}
			for _, backend := range backends {
				backend.mutex.Lock()
				commits := backend.commits
				backend.mutex.Unlock()
				if commits != 1 {
					t.Fatalf("sync replay installed again: %d total commits", commits)
				}
			}
			for index, service := range services {
				wireCommand(t, ctx, service, lancontrol.Request{Verb: "leave"})
				assertFixtureNotListening(t, port, 12+index)
			}
			wireCommand(t, ctx, sender, lancontrol.Request{Verb: "leave"})
			assertFixtureNotListening(t, port, 11)
		})
	}
}

func TestCoordinatorSyntheticBlocksUnsafeTargets(t *testing.T) {
	if testing.Short() {
		t.Skip("four-endpoint coordinator exercise disabled in short mode")
	}
	images := fixtureImages(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	port := reserveFixturePort(t)
	sender := coordinator(t, nic, port, 11, makeFixtureBackend(t, images[4]))
	backends := []*fixtureBackend{makeFixtureBackend(t, images[2]), makeFixtureBackend(t, images[3]), makeFixtureBackend(t, images[2])}
	backends[0].draft = true
	fork, err := images[2].history.Append(distchunk.Sum([]byte("different r2 revision")).String())
	if err != nil {
		t.Fatal(err)
	}
	fork, err = fork.Append(backends[1].exported.V1.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	backends[1].exported.Release = &fork
	backends[2].free = 0
	services := make([]*lanservice.Service, len(backends))
	wireCommand(t, ctx, sender, lancontrol.Request{Verb: "enter", Role: "sender", Interface: nic})
	for index, backend := range backends {
		services[index] = coordinator(t, nic, port, 12+index, backend)
		wireCommand(t, ctx, services[index], lancontrol.Request{Verb: "enter", Role: "receiver", Interface: nic})
		ip := fmt.Sprint(fixtureIPBase, 12+index)
		state := wireCommand(t, ctx, sender, lancontrol.Request{Verb: "lookup", IP: ip})
		match := slices.IndexFunc(state.Peers, func(peer lancontrol.Peer) bool { return peer.IP == ip })
		if match < 0 {
			t.Fatalf("missing peer %s", ip)
		}
		peer := state.Peers[match]
		if index < 2 {
			want := []string{"blocked", "conflict"}[index]
			if peer.Action != want {
				t.Fatalf("unsafe target not identified: %+v, expected %s", peer, want)
			}
			if _, err := sender.Command(ctx, lancontrol.Request{Verb: "send", Peers: []string{peer.ID}, Topology: "p2p"}); err == nil {
				t.Fatalf("allowed selecting %s target", want)
			}
			continue
		}
		wireCommand(t, ctx, sender, lancontrol.Request{Verb: "send", Peers: []string{peer.ID}, Topology: "p2p"})
		service := services[index]
		offer := waitCoordinator(t, ctx, service, func(state lancontrol.Snapshot) bool { return len(state.Offers) == 1 }).Offers[0]
		wireCommand(t, ctx, service, lancontrol.Request{Verb: "accept", OfferID: offer.ID})
		waitCoordinator(t, ctx, service, func(state lancontrol.Snapshot) bool { return state.Phase == "failed" })
		if entries, err := os.ReadDir(backend.working); err != nil || len(entries) != 0 {
			t.Fatalf("low-space fixture created candidates: %v, %v", entries, err)
		}
	}
	for index, backend := range backends {
		backend.mutex.Lock()
		commits := backend.commits
		backend.mutex.Unlock()
		if commits != 0 {
			t.Fatalf("unsafe receiver %d committed %d times", index, commits)
		}
	}
}

func reserveFixturePort(t *testing.T) int {
	t.Helper()
	for range 8 {
		listeners := make([]net.Listener, 0, 4)
		port := 0
		for ipv4 := 11; ipv4 <= 14; ipv4++ {
			listener, err := net.Listen("tcp4", fmt.Sprintf("%s%d:%d", fixtureIPBase, ipv4, port))
			if err != nil {
				break
			}
			listeners = append(listeners, listener)
			port = listener.Addr().(*net.TCPAddr).Port
		}
		for _, listener := range listeners {
			_ = listener.Close()
		}
		if len(listeners) == 4 {
			return port
		}
	}
	t.Fatal("could not find a common port on the four loopback aliases")
	return 0
}

func assertFixtureNotListening(t *testing.T, port, ipv4 int) {
	t.Helper()
	address := fmt.Sprintf("%s%d:%d", fixtureIPBase, ipv4, port)
	connection, err := net.DialTimeout("tcp4", address, 250*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		t.Fatalf("coordinator listens at %s in ordinary mode", address)
	}
}

func fixtureLoopbackNIC(t *testing.T) string {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, nic := range interfaces {
		if nic.Flags&(net.FlagLoopback|net.FlagUp) == net.FlagLoopback|net.FlagUp {
			return nic.Name
		}
	}
	t.Fatal("no up loopback interface; refusing to test on the LAN")
	return ""
}

func checkLoopbackAliases(t *testing.T, nic string) {
	t.Helper()
	for ipv4 := 11; ipv4 <= 14; ipv4++ {
		ip := netip.MustParseAddr(fmt.Sprint(fixtureIPBase, ipv4))
		node, err := distnet.Start(distnet.Config{BindIP: ip, Interface: nic, Name: "landist-alias-preflight"})
		if err != nil {
			if strings.Contains(err.Error(), "not assigned to the selected up interface") && !loopbackAliasAssigned(t, nic, ip) {
				t.Skipf("coordinator needs 127.0.0.11–14 on the loopback interface; unsupported alias %s: %v", ip, err)
			}
			t.Fatal(err)
		}
		if err := node.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func loopbackAliasAssigned(t *testing.T, name string, ip netip.Addr) bool {
	t.Helper()
	iface, err := net.InterfaceByName(name)
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := iface.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		if prefix, err := netip.ParsePrefix(address.String()); err == nil && prefix.Addr() == ip {
			return true
		}
	}
	return false
}

func coordinator(t *testing.T, nic string, port, ipv4 int, backend lanservice.Backend) *lanservice.Service {
	t.Helper()
	ip := netip.MustParseAddr(fmt.Sprint(fixtureIPBase, ipv4))
	service := lanservice.New(lanservice.Config{Backend: backend, Port: port, Name: fmt.Sprint("landist-qa-", ipv4),
		CacheDir: t.TempDir(),
		Interfaces: func() ([]lancontrol.Interface, error) {
			return []lancontrol.Interface{{Name: nic, IP: ip.String()}}, nil
		},
		Prefix: func(name string, candidate netip.Addr) (netip.Prefix, error) {
			if name != nic || candidate != ip {
				return netip.Prefix{}, fmt.Errorf("refusing non-fixture interface %s %s", name, candidate)
			}
			return netip.PrefixFrom(candidate, 8).Masked(), nil
		}})
	t.Cleanup(func() { service.Close() })
	return service
}

func wireCommand(t *testing.T, ctx context.Context, service *lanservice.Service, req lancontrol.Request) lancontrol.Snapshot {
	t.Helper()
	snapshot, err := service.Command(ctx, req)
	if err != nil {
		t.Fatalf("coordinator %s: %v (%+v)", req.Verb, err, snapshot)
	}
	if req.Verb == "enter" {
		return waitCoordinator(t, ctx, service, func(state lancontrol.Snapshot) bool { return state.Phase == "ready" })
	}
	return snapshot
}

func waitCoordinator(t *testing.T, ctx context.Context, service *lanservice.Service, ready func(lancontrol.Snapshot) bool) lancontrol.Snapshot {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		state := wireCommand(t, ctx, service, lancontrol.Request{Verb: "status"})
		if ready(state) {
			return state
		}
		if state.Phase == "failed" || state.Phase == "inspection-failed" {
			t.Fatalf("coordinator reported failure: %+v", state)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for coordinator: %+v", state)
		}
	}
}

func completedPeer(peer lancontrol.Peer) bool {
	return peer.Phase == "done"
}
