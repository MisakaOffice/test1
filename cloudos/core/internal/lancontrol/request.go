package lancontrol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"regexp"
	"slices"
)

const MaxCommand = 16 << 10

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)
var ifname = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,14}$`)
var instanceID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var errRequest = errors.New("同传命令或参数无效")

type Request struct {
	Verb                string   `json:"-"`
	Role                string   `json:"role,omitempty"`
	Interface           string   `json:"interface,omitempty"`
	LinuxInstance       string   `json:"linuxInstance,omitempty"`
	WindowsFirstInstall bool     `json:"windowsFirstInstall,omitempty"`
	IP                  string   `json:"ip,omitempty"`
	Peers               []string `json:"peers,omitempty"`
	Topology            string   `json:"topology,omitempty"`
	OfferID             string   `json:"offerId,omitempty"`
}

func Parse(verb string, input io.Reader) (Request, error) {
	var req Request
	var fields []string
	switch verb {
	case "status", "interfaces", "discover", "cancel", "discard", "leave", "reference":
	case "enter":
		fields = []string{"role", "interface"}
	case "lookup":
		fields = []string{"ip"}
	case "send":
		fields = []string{"peers", "topology"}
	case "accept", "reject":
		fields = []string{"offerId"}
	default:
		return req, errRequest
	}
	raw, err := io.ReadAll(io.LimitReader(input, MaxCommand+1))
	if err != nil || len(raw) > MaxCommand {
		return req, errRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return req, errRequest
	}
	seen := map[string]bool{}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if verb == "enter" && (name == "linuxInstance" || name == "windowsFirstInstall") && !seen[name] {
			fields = append(fields, name)
		}
		if err != nil || !ok || !slices.Contains(fields, name) || seen[name] {
			return req, errRequest
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return req, errRequest
		}
	}
	if len(seen) != len(fields) || json.Unmarshal(raw, &req) != nil {
		return Request{}, errRequest
	}
	req.Verb = verb
	switch verb {
	case "enter":
		if !ifname.MatchString(req.Interface) || req.Role != "sender" && req.Role != "receiver" {
			return Request{}, errRequest
		}
		if seen["windowsFirstInstall"] && (!req.WindowsFirstInstall || req.Role != "receiver" || seen["linuxInstance"]) {
			return Request{}, errRequest
		}
		if seen["linuxInstance"] && !(req.LinuxInstance == "new" && req.Role == "receiver") &&
			(!instanceID.MatchString(req.LinuxInstance) || req.LinuxInstance == "00000000000000000000000000000000") {
			return Request{}, errRequest
		}
	case "lookup":
		ip, err := netip.ParseAddr(req.IP)
		if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsMulticast() {
			return Request{}, errRequest
		}
	case "send":
		if len(req.Peers) == 0 || len(req.Peers) > 128 || req.Topology != "p2p" && req.Topology != "chain" {
			return Request{}, errRequest
		}
		ids := map[string]bool{}
		for _, id := range req.Peers {
			if !identifier.MatchString(id) || ids[id] {
				return Request{}, errRequest
			}
			ids[id] = true
		}
	case "accept", "reject":
		if !identifier.MatchString(req.OfferID) {
			return Request{}, errRequest
		}
	}
	return req, nil
}
