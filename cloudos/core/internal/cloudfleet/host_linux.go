package cloudfleet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/shared/autojoin"
	"clouddesktop/shared/fleet"
	"clouddesktop/shared/vhdhandoff"
)

const configPath = "/etc/tci/cloudos-fleet.json"
const stateDir = "/var/lib/cloudos-fleet"
const statePath = stateDir + "/state.json"

func secureDirectory(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 || current == stateDir && info.Mode().Perm() != 0700 {
			return fmt.Errorf("untrusted fleet directory: %s", current)
		}
		if current == "/" {
			return nil
		}
	}
}

func privateFile(path string) ([]byte, error) {
	if err := secureDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	if !privateMode(info.Mode(), stat.Uid, uint64(stat.Nlink)) {
		return nil, errors.New("fleet files must be root-owned regular files, mode 0400 or 0600, without links")
	}
	const maximum = 256 << 10
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if len(data) > maximum {
		return nil, errors.New("oversized fleet file")
	}
	return data, err
}

func readText(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}

func hostMetrics(device *net.Interface) func() (fleet.Inventory, fleet.Metrics) {
	hostname, _ := os.Hostname()
	info := fleet.Inventory{
		OS:             "cloudos",
		AgentVersion:   "cloudos-fleet/1",
		CloudOSVersion: Version,
		DeviceType:     "TCI",
		IPMode:         detectLinuxIPMode(device),
		Version:        readText("/proc/sys/kernel/osrelease"),
		MAC:            device.HardwareAddr.String(),
		Hostname:       hostname,
		Cores:          runtime.NumCPU(),
	}
	for line := range strings.SplitSeq(readText("/proc/cpuinfo"), "\n") {
		key, value, _ := strings.Cut(line, ":")
		if strings.TrimSpace(key) == "model name" {
			info.CPU = strings.TrimSpace(value)
			break
		}
	}
	var previous samples
	return func() (fleet.Inventory, fleet.Metrics) {
		info.IP = ""
		addresses, _ := device.Addrs()
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() {
				info.IP = ip.String()
				break
			}
		}
		var available uint64
		for line := range strings.SplitSeq(readText("/proc/meminfo"), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			value, _ := strconv.ParseUint(fields[1], 10, 64)
			switch fields[0] {
			case "MemTotal:":
				info.MemoryBytes = value * 1024
			case "MemAvailable:":
				available = value * 1024
			}
		}
		counter := func(name string) uint64 {
			value, _ := strconv.ParseUint(readText("/sys/class/net/"+device.Name+"/statistics/"+name), 10, 64)
			return value
		}
		seconds, _, _ := strings.Cut(readText("/proc/uptime"), ".")
		uptime, _ := strconv.ParseUint(seconds, 10, 64)
		cpu, _, _ := strings.Cut(readText("/proc/stat"), "\n")
		metrics := previous.update(cpu, info.MemoryBytes, available, counter("rx_bytes"), counter("tx_bytes"), uptime)
		var disk syscall.Statfs_t
		if syscall.Statfs("/", &disk) == nil && disk.Blocks > 0 {
			info.DiskBytes = disk.Blocks * uint64(disk.Bsize)
			metrics.DiskFreeBytes = disk.Bavail * uint64(disk.Bsize)
			metrics.DiskPercent = 100 * float64(disk.Blocks-disk.Bfree) / float64(disk.Blocks)
		}
		return info, metrics
	}
}

func detectLinuxIPMode(device *net.Interface) string {
	if _, err := os.Stat(filepath.Join("/run/systemd/netif/leases", strconv.Itoa(device.Index))); err == nil {
		return "自动"
	}
	if mode := parseInterfaceIPMode(device.Name, readText("/etc/network/interfaces")); mode != "" {
		return mode
	}
	paths, _ := filepath.Glob("/etc/network/interfaces.d/*")
	for _, path := range paths {
		if mode := parseInterfaceIPMode(device.Name, readText(path)); mode != "" {
			return mode
		}
	}
	paths, _ = filepath.Glob("/etc/NetworkManager/system-connections/*")
	for _, path := range paths {
		if mode := parseNetworkManagerIPMode(device.Name, readText(path)); mode != "" {
			return mode
		}
	}
	return ""
}

func schedulePower(ctx context.Context, kind string, delay int) error {
	program := "/usr/sbin/shutdown"
	args := powerArgs(kind, delay)
	if delay == fleet.FastPowerSeconds && (kind == "reboot" || kind == "shutdown") {
		action := "reboot"
		if kind == "shutdown" {
			action = "poweroff"
		}
		deadline := time.Now().Add(time.Duration(delay) * time.Second).UnixMicro()
		program = "/usr/bin/busctl"
		args = []string{"call", "org.freedesktop.login1", "/org/freedesktop/login1", "org.freedesktop.login1.Manager", "ScheduleShutdown", "st", action, strconv.FormatInt(deadline, 10)}
	}
	if args == nil {
		return errors.New("invalid power request")
	}
	command := exec.CommandContext(ctx, program, args...)
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	return command.Run()
}

func Run(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("cloudos-fleet requires root")
	}
	data, err := privateFile(configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cfg, err := parseConfig(data)
	if err != nil {
		return err
	}
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	if !installed(string(cmdline), readText("/proc/self/mountinfo")) {
		return errors.New("cloudos-fleet requires an installed CloudOS root")
	}
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	_, err = disklayout.InstalledStorageCapacity(check)
	cancel()
	if err != nil {
		return fmt.Errorf("verify installed CloudOS disk: %w", err)
	}
	bootID := readText("/proc/sys/kernel/random/boot_id")
	machineID := readText("/etc/machine-id")
	if !vhdhandoff.ValidUUID(bootID) || len(machineID) != 32 || strings.Trim(machineID, "0123456789abcdef") != "" || strings.Trim(machineID, "0") == "" {
		return errors.New("invalid Linux machine or boot identity")
	}
	if err = os.Mkdir(stateDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err = secureDirectory(stateDir); err != nil {
		return err
	}
	lock, err := os.Open(stateDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock fleet state: %w", err)
	}
	agent := service{
		cfg: cfg, bootID: bootID, machineID: machineID, inventory: Inventory, boot: Boot, power: schedulePower,
		prepareLAN: PrepareLAN, lanStatus: LANStatus, join: autojoin.Join, find: autojoin.Find,
		persist: func(state credentials) error { return saveState(statePath, state) },
	}
	data, err = privateFile(statePath)
	if err == nil {
		agent.state, err = parseState(data, cfg, machineID)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if !cfg.AutoJoin && cfg.EnrollmentToken == "" {
		return errors.New("first enrollment requires enrollment_token")
	}
	if err := ensureNetwork(ctx); err != nil {
		return err
	}
	devices, err := net.Interfaces()
	if err != nil {
		return err
	}
	hostname, _ := os.Hostname()
	device, err := agent.cfg.resolveHost(devices, agent.state.MAC, hostname)
	if err != nil {
		return err
	}
	agent.measure = hostMetrics(device)
	if !cfg.AutoJoin {
		agent.client = newClient()
	}
	defer func() {
		if agent.client != nil {
			agent.client.CloseIdleConnections()
		}
	}()
	delay := time.Second
	for ctx.Err() == nil {
		err = agent.tick(ctx)
		if err != nil && ctx.Err() == nil && !errors.Is(err, autojoin.ErrPending) {
			log.Printf("cloudos-fleet: %v", err)
			delay = min(delay*2, time.Minute)
		} else {
			if agent.taskWait {
				delay = time.Second
				continue
			}
			delay = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
	return nil
}
