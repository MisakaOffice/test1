package disklayout

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
)

type fleetConfig struct {
	AutoJoin   bool   `json:"auto_join"`
	MAC        string `json:"mac,omitempty"`
	ManagerPin string `json:"manager_pin,omitempty"`
	JoinTicket string `json:"join_ticket,omitempty"`
}

func (target installTarget) fleetCmdline(read func(string) ([]byte, error)) (string, error) {
	if target.SourceRoot != fetchRoot || !strings.HasPrefix(target.sourceDisks, "pxe:") {
		return "", nil
	}
	data, err := read("/proc/cmdline")
	if err != nil || !fetchBoot(string(data)) {
		return "", errors.New("cannot verify PXE installation parameters")
	}
	return string(data), nil
}

func installFleetConfig(cmdline string) fleetConfig {
	cfg := fleetConfig{AutoJoin: true}
	if !fetchBoot(cmdline) {
		return cfg
	}
	values := map[string]string{}
	for field := range strings.FieldsSeq(cmdline) {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "BOOTIF", "cloudos.manager", "cloudos.join":
			if _, duplicate := values[key]; duplicate {
				value = ""
			}
			values[key] = value
		}
	}
	if raw, ok := strings.CutPrefix(values["BOOTIF"], "01-"); ok && len(raw) == 17 && strings.Count(raw, "-") == 5 {
		if mac, err := net.ParseMAC(raw); err == nil && len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00" {
			cfg.MAC = mac.String()
		}
	}
	valid := func(value string) bool {
		return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == "" && strings.Trim(value, "0") != ""
	}
	if pin := values["cloudos.manager"]; valid(pin) {
		cfg.ManagerPin = pin
		if ticket := values["cloudos.join"]; cfg.MAC != "" && valid(ticket) {
			cfg.JoinTicket = ticket
		}
	}
	return cfg
}

func writeFleetConfig(root *os.Root, cmdline string) error {
	const path = "etc/tci/cloudos-fleet.json"
	if info, err := root.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("unsafe existing fleet configuration")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := json.Marshal(installFleetConfig(cmdline))
	if err != nil {
		return err
	}
	return writeInstallFile(root, path, append(data, '\n'), 0600)
}
