package cloudfleet

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"

	"clouddesktop/shared/autojoin"
)

func validJoinKey(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == "" && strings.Trim(value, "0") != ""
}

func validManagerURL(origin string) bool {
	host, ok := strings.CutPrefix(origin, "https://")
	if !ok {
		return false
	}
	address, err := netip.ParseAddrPort(host)
	return err == nil && address.Port() != 0 && address.Addr().Is4() && (address.Addr().IsPrivate() || address.Addr().IsLoopback())
}

func validMAC(mac net.HardwareAddr) bool {
	return len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00"
}

func selectInterface(devices []net.Interface, preferred string) (*net.Interface, error) {
	var selected *net.Interface
	for index := range devices {
		device := &devices[index]
		if !validMAC(device.HardwareAddr) || device.Flags&net.FlagLoopback != 0 {
			continue
		}
		if preferred != "" {
			if device.HardwareAddr.String() == preferred {
				return device, nil
			}
			continue
		}
		if device.Flags&net.FlagUp == 0 || device.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		if selected == nil || device.Flags&net.FlagRunning > selected.Flags&net.FlagRunning ||
			device.Flags&net.FlagRunning == selected.Flags&net.FlagRunning && device.Index < selected.Index {
			selected = device
		}
	}
	if selected == nil {
		return nil, errors.New("no matching local fleet interface")
	}
	return selected, nil
}

func (cfg *config) resolveHost(devices []net.Interface, savedMAC, hostname string) (*net.Interface, error) {
	preferred := cfg.MAC
	if savedMAC != "" {
		preferred = savedMAC
	}
	device, err := selectInterface(devices, preferred)
	if err != nil {
		return nil, err
	}
	cfg.MAC = device.HardwareAddr.String()
	if cfg.AutoJoin && cfg.Name == "" {
		cfg.Name = hostname
		if !validText(hostname, 128) || strings.EqualFold(hostname, "cloudos") || strings.EqualFold(hostname, "localhost") {
			cfg.Name = "CloudOS-" + strings.ReplaceAll(cfg.MAC, ":", "")
		}
	}
	return device, nil
}

func (agent *service) connect(ctx context.Context) error {
	if agent.state.Token != "" {
		if agent.client == nil {
			client, err := autojoin.Client(agent.state.Pin)
			if err != nil {
				return errors.New("invalid saved manager certificate")
			}
			agent.client = client
		}
		return nil
	}
	if agent.state.JoinSecret == "" {
		pending := credentials{MAC: agent.cfg.MAC, MachineID: agent.machineID, Pin: agent.cfg.ManagerPin, JoinSecret: autojoin.NewSecret(), JoinName: agent.cfg.Name}
		if err := agent.commit(pending); err != nil {
			return err
		}
	}
	req := autojoin.Request{Secret: agent.state.JoinSecret, MAC: agent.state.MAC, Name: agent.state.JoinName, OS: "cloudos", InstanceID: "cloudos", Ticket: agent.cfg.JoinTicket}
	binding, err := agent.join(ctx, req, agent.state.Pin)
	if errors.Is(err, autojoin.ErrPending) {
		return autojoin.ErrPending
	}
	if err != nil || !validManagerURL(binding.URL) || agent.state.Pin != "" && binding.Pin != agent.state.Pin || binding.TerminalID <= 0 || !validText(binding.Token, 4096) {
		return errors.New("fleet discovery or enrollment failed")
	}
	client, err := autojoin.Client(binding.Pin)
	if err != nil {
		return errors.New("invalid manager certificate")
	}
	bound := credentials{ServerURL: binding.URL, Pin: binding.Pin, MAC: agent.state.MAC, MachineID: agent.machineID, TerminalID: binding.TerminalID, Token: binding.Token}
	if err := agent.commit(bound); err != nil {
		client.CloseIdleConnections()
		return err
	}
	agent.client = client
	return nil
}

func (agent *service) rediscover(ctx context.Context) error {
	origin, err := agent.find(ctx, agent.state.Pin)
	if err != nil || !validManagerURL(origin) {
		return errors.New("bound fleet manager unavailable")
	}
	if origin == agent.state.ServerURL {
		return nil
	}
	next := agent.state
	next.ServerURL = origin
	return agent.commit(next)
}
