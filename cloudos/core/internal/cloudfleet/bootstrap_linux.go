package cloudfleet

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	linkReadyTimeout = 4 * time.Second
	dhcpLeaseTimeout = 10 * time.Second
)

func ensureNetwork(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	devices, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("enumerate network interfaces: %w", err)
	}
	candidates := ethernetCandidates(devices)
	if len(candidates) == 0 {
		return errors.New("no local Ethernet interface")
	}
	for _, device := range candidates {
		if interfaceHasIPv4(device.Index) {
			return nil
		}
	}
	for _, device := range candidates {
		if err := bringLinkUp(ctx, device.Name); err != nil {
			log.Printf("cloudos-fleet: bring up %s: %v", device.Name, err)
		}
	}
	for _, device := range candidates {
		if interfaceHasIPv4(device.Index) {
			return nil
		}
		if !waitLinkRunning(ctx, device.Index, linkReadyTimeout) {
			continue
		}
		if err := leaseIPv4(ctx, device.Name); err != nil {
			log.Printf("cloudos-fleet: DHCP on %s: %v", device.Name, err)
		}
		if interfaceHasIPv4(device.Index) {
			return nil
		}
	}
	return errors.New("no IPv4 address acquired on local Ethernet interface")
}

func interfaceHasIPv4(index int) bool {
	device, err := net.InterfaceByIndex(index)
	if err != nil {
		return false
	}
	addresses, err := device.Addrs()
	return err == nil && hasGlobalIPv4(addresses)
}

func bringLinkUp(ctx context.Context, name string) error {
	device, err := net.InterfaceByName(name)
	if err != nil {
		return err
	}
	if device.Flags&net.FlagUp != 0 {
		return nil
	}
	ip, err := networkTool("ip")
	if err != nil {
		return err
	}
	commandCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output, err := runNetworkTool(commandCtx, ip, "link", "set", "dev", name, "up")
	if err != nil {
		return fmt.Errorf("%w: %s", err, toolDetail(output))
	}
	return nil
}

func waitLinkRunning(ctx context.Context, index int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		device, err := net.InterfaceByIndex(index)
		if err == nil && device.Flags&net.FlagRunning != 0 {
			return true
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func leaseIPv4(ctx context.Context, name string) error {
	dhclient, err := networkTool("dhclient")
	if err != nil {
		return err
	}
	commandCtx, cancel := context.WithTimeout(ctx, dhcpLeaseTimeout)
	defer cancel()
	output, err := runNetworkTool(commandCtx, dhclient, "-1", "-4", "-v", name)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(commandCtx.Err(), context.DeadlineExceeded) {
		return errors.New("DHCP timed out")
	}
	return fmt.Errorf("%w: %s", err, toolDetail(output))
}

func networkTool(name string) (string, error) {
	var candidates []string
	switch name {
	case "ip":
		candidates = []string{"/usr/sbin/ip", "/sbin/ip", "/usr/bin/ip", "/bin/ip"}
	case "dhclient":
		candidates = []string{"/usr/sbin/dhclient", "/sbin/dhclient", "/usr/bin/dhclient", "/bin/dhclient"}
	default:
		return "", fmt.Errorf("unsupported network tool %q", name)
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("network tool %s not found", name)
}

func runNetworkTool(ctx context.Context, path string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, path, args...)
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	return command.CombinedOutput()
}

func toolDetail(output []byte) string {
	detail := strings.TrimSpace(string(output))
	if len(detail) > 200 {
		detail = detail[len(detail)-200:]
	}
	return detail
}
