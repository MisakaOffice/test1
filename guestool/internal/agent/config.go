package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"clouddesktop/shared/fleet"
)

const linuxConfigPath = "/etc/guestool/agent.json"

func ensureInitialConfig(path string) error {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	directory := filepath.Dir(path)
	if err := os.Mkdir(directory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	root, err := openState(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	return writePrivate(root, filepath.Base(path), []byte(`{"auto_join":true,"allow_power":false}`))
}

func (service *Service) applySettings(settings fleet.Settings) error {
	settings.ServerURL = strings.TrimRight(strings.TrimSpace(settings.ServerURL), "/")
	settings.EnrollmentToken = strings.TrimSpace(settings.EnrollmentToken)
	settings.Name = strings.TrimSpace(settings.Name)
	if len(settings.Name) > 128 || strings.IndexFunc(settings.Name, unicode.IsControl) >= 0 || len(settings.EnrollmentToken) > 4096 {
		return errors.New("invalid management settings")
	}
	service.cycle.Lock()
	defer service.cycle.Unlock()
	next := service.config
	if !trustedServer(settings.ServerURL) && !(next.AutoJoin && next.ServerURL == "" && settings.ServerURL == "" && settings.EnrollmentToken == "") {
		return errors.New("invalid management address")
	}
	if next.StateDir != "" {
		return errors.New("external identity mode requires administrator-managed configuration")
	}
	if next.path == "" {
		return errors.New("no config file")
	}
	if settings.ServerURL != strings.TrimRight(next.ServerURL, "/") && settings.EnrollmentToken == "" {
		return errors.New("new server requires enrollment token")
	}
	if settings.EnrollmentToken != "" {
		if !validToken(settings.EnrollmentToken) || (next.TerminalToken != "" && settings.ServerURL == strings.TrimRight(next.ServerURL, "/")) {
			return errors.New("invalid token or device already enrolled on this server")
		}
		next.TerminalID, next.TerminalToken, next.Group = 0, "", ""
		if service.config.TerminalToken != "" || settings.ServerURL != strings.TrimRight(next.ServerURL, "/") {
			next.AllowReturn = false
			next.CloudOSDefaultBootConfirmed = false
		}
		next.DeviceMAC = ""
		next.AutoJoin, next.ServerPin, next.JoinSecret = false, "", ""
		next.EnrollmentToken = settings.EnrollmentToken
		next.PowerReceipts = nil
	}
	next.ServerURL, next.Name, next.AllowPower = settings.ServerURL, settings.Name, settings.AllowPower
	if err := saveConfig(next); err != nil {
		return errors.New("could not save settings")
	}
	service.config, service.needsSave = next, false
	if settings.EnrollmentToken != "" {
		service.waiting = false
		service.client = NewClient(next.ServerURL)
		service.handoff = ""
		service.pending, service.seen, service.order = nil, nil, nil
		service.lastError = ""
		service.resetLocal()
	}
	service.publishStatus(false)
	return nil
}

func validToken(token string) bool {
	if len(token) == 0 || len(token) > 4096 {
		return false
	}
	for _, char := range token {
		if char < 33 || char > 126 {
			return false
		}
	}
	return true
}

func saveConfig(config Config) error {
	if config.StateDir != "" {
		return config.saveExternal()
	}
	file, err := privateTemp(filepath.Dir(config.path))
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	encoder := json.NewEncoder(file)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(config)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), config.path)
}
