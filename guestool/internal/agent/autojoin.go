package agent

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"runtime"
	"strings"

	"clouddesktop/shared/autojoin"
)

var errBinding = errors.New("invalid automatic management binding")

func pinnedEndpoint(raw string) bool {
	endpoint, err := url.Parse(raw)
	if err != nil || !trustedServer(raw) || endpoint.Scheme != "https" || strings.TrimRight(endpoint.Path, "/") != "" {
		return false
	}
	address, err := netip.ParseAddr(endpoint.Hostname())
	return err == nil && address.Is4() && (address.IsPrivate() || address.IsLoopback())
}

func (config *Config) validateConnection() error {
	if config.ServerPin != "" {
		if config.StateDir != "" || config.EnrollmentToken != "" || config.JoinSecret != "" {
			return errBinding
		}
		if canonicalMAC(config.DeviceMAC) == "" || canonicalMAC(config.DeviceMAC) != canonicalMAC(config.MAC) {
			return errBinding
		}
		_, err := config.pinnedClient()
		return err
	}
	if config.AutoJoin && config.ServerURL == "" {
		if config.StateDir != "" || config.TerminalID != 0 || config.TerminalToken != "" || config.EnrollmentToken != "" || len(config.PowerReceipts) != 0 {
			return errBinding
		}
		secret := config.JoinSecret
		if secret != "" && (len(secret) != 64 || strings.Trim(secret, "0123456789abcdef") != "" || strings.Trim(secret, "0") == "" || canonicalMAC(config.DeviceMAC) == "") {
			return errBinding
		}
		return nil
	}
	if config.JoinSecret != "" || config.AutoJoin && config.TerminalToken != "" {
		return errBinding
	}
	config.AutoJoin = false
	if !trustedServer(config.ServerURL) {
		return errors.New("server_url requires HTTPS or loopback HTTP")
	}
	return nil
}

func (config Config) pinnedClient() (*Client, error) {
	if !pinnedEndpoint(config.ServerURL) || !validToken(config.TerminalToken) || config.TerminalID <= 0 {
		return nil, errBinding
	}
	client, err := autojoin.Client(config.ServerPin)
	if err != nil {
		return nil, errBinding
	}
	return &Client{baseURL: strings.TrimRight(config.ServerURL, "/"), token: config.TerminalToken, http: client}, nil
}

func (service *Service) enroll(ctx context.Context) error {
	next := service.config
	address := canonicalMAC(service.inventory.MAC)
	if next.path == "" || next.ServerURL != "" || next.validateConnection() != nil {
		return errBinding
	}
	if address == "" || next.DeviceMAC != "" && canonicalMAC(next.DeviceMAC) != address || next.MAC != "" && canonicalMAC(next.MAC) != address {
		return errBinding
	}
	if next.JoinSecret == "" {
		next.JoinSecret, next.DeviceMAC = autojoin.NewSecret(), address
		if err := saveConfig(next); err != nil {
			return errors.New("cannot persist automatic enrollment request")
		}
		service.config = next
	}
	result, err := service.join(ctx, autojoin.Request{
		Secret: next.JoinSecret, Name: next.Name, MAC: address, OS: runtime.GOOS, InstanceID: next.InstanceID,
	}, "")
	if errors.Is(err, autojoin.ErrPending) {
		service.waiting = true
		return nil
	}
	if err != nil {
		return errors.New("automatic enrollment unavailable")
	}
	if result.InstanceID != "" {
		if !validInstance(result.InstanceID) || next.InstanceID != "" && next.InstanceID != result.InstanceID {
			return errBinding
		}
		next.InstanceID = result.InstanceID
	}
	next.ServerURL, next.ServerPin = result.URL, result.Pin
	next.TerminalID, next.TerminalToken = result.TerminalID, result.Token
	next.MAC, next.JoinSecret = address, ""
	client, err := next.pinnedClient()
	if err != nil {
		return err
	}
	if err := saveConfig(next); err != nil {
		return errors.New("cannot persist approved identity")
	}
	service.config, service.client, service.handoff = next, client, ""
	return nil
}

func (service *Service) rediscover(ctx context.Context) {
	next := service.config
	address, err := service.find(ctx, next.ServerPin)
	if err != nil || address == next.ServerURL || !pinnedEndpoint(address) {
		return
	}
	next.ServerURL = address
	if saveConfig(next) == nil {
		service.config = next
		service.client.baseURL = strings.TrimRight(address, "/")
	}
}
