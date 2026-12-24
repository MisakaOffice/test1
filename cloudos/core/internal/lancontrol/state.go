package lancontrol

import (
	"net"
	"net/netip"
	"sort"
)

type Interface struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
}
type Peer struct {
	Forwarded   int64  `json:"forwardedBytes,omitempty"`
	Resumed     int64  `json:"resumedBytes,omitempty"`
	Rate        int64  `json:"bytesPerSecond,omitempty"`
	Retries     int64  `json:"retryCount,omitempty"`
	Free        uint64 `json:"freeBytes,omitempty"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	IP          string `json:"ip"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Revision    uint64 `json:"revision"`
	Action      string `json:"action"`
	Behind      uint64 `json:"behind"`
	Total       int64  `json:"totalBytes"`
	Completed   int64  `json:"completedBytes"`
	Phase       string `json:"phase"`
	Message     string `json:"message,omitempty"`
}
type Offer struct {
	ID          string `json:"id"`
	Sender      string `json:"sender"`
	IP          string `json:"ip"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Revision    uint64 `json:"revision"`
	Action      string `json:"action"`
	Behind      uint64 `json:"behind"`
	Total       int64  `json:"totalBytes"`
}
type Snapshot struct {
	WindowsFirstInstall bool        `json:"windowsFirstInstall,omitempty"`
	LinuxInstance       string      `json:"linuxInstance,omitempty"`
	Forwarded           int64       `json:"forwardedBytes,omitempty"`
	Resumed             int64       `json:"resumedBytes,omitempty"`
	Rate                int64       `json:"bytesPerSecond,omitempty"`
	Retries             int64       `json:"retryCount,omitempty"`
	Role                string      `json:"role"`
	Phase               string      `json:"phase"`
	Interfaces          []Interface `json:"interfaces"`
	Peers               []Peer      `json:"peers"`
	Offers              []Offer     `json:"offers"`
	Revision            uint64      `json:"revision"`
	Completed           int64       `json:"completedBytes"`
	Total               int64       `json:"totalBytes"`
	Message             string      `json:"message,omitempty"`
	Fingerprint         string      `json:"fingerprint,omitempty"`
}

func Interfaces() ([]Interface, error) {
	items, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	choices := []Interface{}
	for _, nic := range items {
		if nic.Flags&net.FlagUp == 0 || nic.Flags&net.FlagLoopback != 0 || !ifname.MatchString(nic.Name) {
			continue
		}
		addrs, err := nic.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			prefix, err := netip.ParsePrefix(addr.String())
			if err != nil {
				continue
			}
			ip := prefix.Addr().Unmap()
			if ip.Is4() && !ip.IsLoopback() && !ip.IsMulticast() && !ip.IsUnspecified() {
				choices = append(choices, Interface{nic.Name, ip.String()})
				break
			}
		}
	}
	sort.Slice(choices, func(i, j int) bool { return choices[i].Name < choices[j].Name })
	return choices, nil
}

func Off() (Snapshot, error) {
	choices, err := Interfaces()
	return Snapshot{Role: "off", Phase: "idle", Interfaces: choices, Peers: []Peer{}, Offers: []Offer{}}, err
}
