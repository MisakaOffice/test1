package cloudfleet

import (
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"clouddesktop/cloudos/core/internal/nativegate"
)

type config struct {
	AutoJoin        bool              `json:"auto_join,omitempty"`
	ManagerPin      string            `json:"manager_pin,omitempty"`
	JoinTicket      string            `json:"join_ticket,omitempty"`
	ServerURL       string            `json:"server_url"`
	EnrollmentToken string            `json:"enrollment_token"`
	MAC             string            `json:"mac"`
	Name            string            `json:"name"`
	AllowPower      bool              `json:"allow_power"`
	AllowBoot       bool              `json:"allow_boot"`
	AllowLAN        bool              `json:"allow_lan_prepare"`
	Aliases         map[string]string `json:"aliases"`
}

func privateMode(mode os.FileMode, uid uint32, links uint64) bool {
	return uid == 0 && links == 1 && (mode == 0600 || mode == 0400)
}

type progress struct {
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Message  string `json:"message"`
}

type receipt struct {
	ID     int64    `json:"id"`
	Result progress `json:"result"`
}

type credentials struct {
	Pin        string    `json:"manager_pin,omitempty"`
	JoinSecret string    `json:"join_secret,omitempty"`
	JoinName   string    `json:"join_name,omitempty"`
	ServerURL  string    `json:"server_url"`
	MAC        string    `json:"mac"`
	MachineID  string    `json:"machine_id"`
	TerminalID int64     `json:"terminal_id"`
	Token      string    `json:"terminal_token"`
	Last       int64     `json:"last_power"`
	LastBoot   int64     `json:"last_boot"`
	Pending    []receipt `json:"pending,omitempty"`
}

func validText(value string, limit int) bool {
	return value != "" && len(value) <= limit && strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func parseConfig(data []byte) (config, error) {
	var cfg config
	if nativegate.StrictJSON(data, &cfg) != nil {
		return config{}, errors.New("invalid fleet configuration JSON")
	}
	if cfg.AutoJoin {
		if cfg.ServerURL != "" || cfg.EnrollmentToken != "" || cfg.ManagerPin != "" && !validJoinKey(cfg.ManagerPin) ||
			cfg.JoinTicket != "" && (cfg.ManagerPin == "" || cfg.MAC == "" || !validJoinKey(cfg.JoinTicket)) {
			return config{}, errors.New("invalid automatic fleet configuration")
		}
	} else {
		if cfg.ManagerPin != "" || cfg.JoinTicket != "" {
			return config{}, errors.New("automatic fleet credentials require auto_join")
		}
		endpoint, err := url.Parse(cfg.ServerURL)
		if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Path != "" && endpoint.Path != "/" || endpoint.RawPath != "" || strings.ContainsAny(cfg.ServerURL, "?#") {
			return config{}, errors.New("server_url must be an origin without credentials, query or fragment")
		}
		host := endpoint.Hostname()
		if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())) {
			return config{}, errors.New("server_url requires HTTPS or loopback HTTP")
		}
		if host == "localhost" && endpoint.Scheme == "http" {
			port := endpoint.Port()
			endpoint.Host = "127.0.0.1"
			if port != "" {
				endpoint.Host = net.JoinHostPort(endpoint.Host, port)
			}
		}
		cfg.ServerURL = strings.TrimSuffix(endpoint.String(), "/")
	}
	if !cfg.AutoJoin || cfg.MAC != "" {
		mac, err := net.ParseMAC(cfg.MAC)
		if err != nil || !validMAC(mac) {
			return config{}, errors.New("invalid fleet MAC")
		}
		cfg.MAC = mac.String()
	}
	if (!cfg.AutoJoin || cfg.Name != "") && !validText(cfg.Name, 128) {
		return config{}, errors.New("invalid fleet name")
	}
	if cfg.EnrollmentToken != "" && !validText(cfg.EnrollmentToken, 4096) {
		return config{}, errors.New("invalid enrollment_token")
	}
	seen := map[string]bool{}
	for id, alias := range cfg.Aliases {
		key := strings.ToLower(alias)
		if !validText(id, 128) || !validText(alias, 128) || seen[key] {
			return config{}, errors.New("invalid or duplicate local alias")
		}
		seen[key] = true
	}
	return cfg, nil
}

func parseState(data []byte, cfg config, machineID string) (credentials, error) {
	var state credentials
	invalid := errors.New("invalid or mismatched fleet credentials; re-pair this installation")
	if nativegate.StrictJSON(data, &state) != nil || state.MachineID != machineID || state.Last < 0 || state.LastBoot < 0 || cfg.MAC != "" && state.MAC != cfg.MAC {
		return credentials{}, invalid
	}
	if cfg.AutoJoin {
		mac, err := net.ParseMAC(state.MAC)
		if err != nil || !validMAC(mac) || mac.String() != state.MAC || cfg.ManagerPin != "" && cfg.ManagerPin != state.Pin {
			return credentials{}, invalid
		}
		if state.JoinSecret != "" {
			if !validJoinKey(state.JoinSecret) || !validText(state.JoinName, 128) || state.Pin != cfg.ManagerPin || state.Token != "" || state.TerminalID != 0 || state.ServerURL != "" || state.Last != 0 || state.LastBoot != 0 || len(state.Pending) != 0 {
				return credentials{}, invalid
			}
			return state, nil
		}
		if !validJoinKey(state.Pin) || !validManagerURL(state.ServerURL) {
			return credentials{}, invalid
		}
	} else if state.ServerURL != cfg.ServerURL || state.Pin != "" || state.JoinSecret != "" {
		return credentials{}, invalid
	}
	if state.JoinName != "" || state.TerminalID <= 0 || !validText(state.Token, 4096) {
		return credentials{}, invalid
	}
	return state, nil
}

func saveState(path string, state credentials) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".fleet-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = errors.Join(json.NewEncoder(file).Encode(state), file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	return nativegate.SyncDir(dir)
}

func installed(cmdline, mountinfo string) bool {
	for field := range strings.FieldsSeq(cmdline) {
		key, _, _ := strings.Cut(field, "=")
		if field == "boot=live" || key == "cloudos.pxe" || key == "fetch" || key == "cloudos.join" || key == "cloudos.manager" {
			return false
		}
	}
	found := false
	for line := range strings.SplitSeq(mountinfo, "\n") {
		if line == "" {
			continue
		}
		left, right, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(fs) < 3 {
			return false
		}
		switch fields[4] {
		case "/run/live/medium", "/lib/live/mount/medium", "/usr/lib/live/mount/medium":
			return false
		case "/":
			if found || fields[3] != "/" || fs[0] != "ext4" || strings.HasPrefix(fields[2], "0:") {
				return false
			}
			found = true
		}
	}
	return found
}
