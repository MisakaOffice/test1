package agent

import (
	"errors"
	"net"
	"strings"
)

func validInstance(value string) bool {
	if value == "" || len(value) > 128 || strings.EqualFold(value, "cloudos") || strings.EqualFold(value, "legacy") || value == "." || value == ".." {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("-_.", char)) {
			return false
		}
	}
	return true
}

func canonicalMAC(value string) string {
	address, err := net.ParseMAC(strings.TrimSpace(value))
	if err != nil || len(address) != 6 || address[0]&1 != 0 || address.String() == "00:00:00:00:00:00" {
		return ""
	}
	return address.String()
}

func (service *Service) checkDevice() error {
	config := &service.config
	observed := canonicalMAC(service.inventory.MAC)
	if config.TerminalToken == "" && config.EnrollmentToken == "" {
		return nil
	}
	expected := config.DeviceMAC
	if expected == "" && config.TerminalToken != "" {
		expected = config.MAC
	}
	if expected != "" && (observed == "" || canonicalMAC(expected) != observed) {
		return errors.New("device identity mismatch; re-pair this installation")
	}
	if config.InstanceID != "" && (observed == "" || config.MAC != "" && canonicalMAC(config.MAC) != observed || config.TerminalToken != "" && config.MAC == "") {
		return errors.New("guest instance requires matching local hardware")
	}
	if config.TerminalToken == "" {
		config.DeviceMAC = observed
	}
	return nil
}

func (service *Service) canPower() bool {
	config := service.config
	return config.AllowPower && config.path != "" && validToken(config.TerminalToken) && config.TerminalToken == service.client.token && trustedServer(service.client.baseURL)
}

func (service *Service) canReturn() bool {
	config := service.config
	observed := canonicalMAC(service.inventory.MAC)
	return service.canPower() && config.AllowReturn && config.CloudOSDefaultBootConfirmed &&
		validInstance(config.InstanceID) && config.TerminalID > 0 && config.EnrollmentToken == "" &&
		observed != "" && canonicalMAC(config.MAC) == observed && (config.DeviceMAC == "" || canonicalMAC(config.DeviceMAC) == observed)
}

func (service *Service) capabilities() []string {
	kinds := []string{"notify", "assist"}
	if service.canPower() {
		kinds = append(kinds, "shutdown", "reboot", "cancel_shutdown")
	}
	if service.canReturn() {
		kinds = append(kinds, "enter_cloudos")
	}
	return kinds
}
