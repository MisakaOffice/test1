package agent

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	pairFile     = "pair.json"
	identityFile = "identity.json"
	guardFile    = "binding.key"
	stateLimit   = 1 << 20
)

var errPrivate = errors.New("guestool: private state path or permissions are unsafe")
var errState = errors.New("guestool: private identity missing, changed or mismatched; administrator review required")

type externalState struct {
	machine string
	file    string
	digest  [32]byte
	key     [32]byte
}

type pairingInput struct {
	ServerURL  string `json:"server_url"`
	InstanceID string `json:"instance_id"`
	MAC        string `json:"mac"`
	Code       string `json:"enrollment_token"`
}

type identity struct {
	Version    int            `json:"version"`
	ServerURL  string         `json:"server_url"`
	InstanceID string         `json:"instance_id"`
	System     string         `json:"system"`
	Machine    string         `json:"machine_sha256"`
	MAC        string         `json:"mac"`
	TerminalID int64          `json:"terminal_id"`
	Token      string         `json:"terminal_token"`
	Receipts   []powerReceipt `json:"power_receipts"`
	Seal       string         `json:"seal,omitempty"`
}

func (saved identity) seal(key [32]byte) string {
	saved.Seal = ""
	data, _ := json.Marshal(saved)
	mac := hmac.New(sha256.New, key[:])
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

func (state *externalState) readKey(root *os.Root) error {
	data, err := readPrivate(root, guardFile)
	if err != nil || len(data) != len(state.key) || [32]byte(data) == ([32]byte{}) {
		return errState
	}
	state.key = [32]byte(data)
	return nil
}

func machineDigest(value string) (string, error) {
	value = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(value), "-", ""))
	if len(value) != 32 || strings.Trim(value, "0") == "" || strings.Trim(value, "f") == "" {
		return "", errState
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errState
	}
	digest := sha256.Sum256([]byte("guestool-identity-v1\x00" + value))
	return hex.EncodeToString(digest[:]), nil
}

func decodePrivate(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		return errState
	}
	return nil
}

func (config Config) MarshalJSON() ([]byte, error) {
	type policy Config
	if config.StateDir != "" {
		config.JoinSecret, config.ServerPin = "", ""
		config.TerminalID, config.TerminalToken, config.EnrollmentToken = 0, "", ""
		config.DeviceMAC, config.MAC, config.PowerReceipts = "", "", nil
	}
	return json.Marshal(policy(config))
}

func (config *Config) loadExternal(machine func() (string, error), policy []byte) error {
	if !validInstance(config.InstanceID) || config.TerminalID != 0 || config.TerminalToken != "" || config.EnrollmentToken != "" || config.DeviceMAC != "" || config.PowerReceipts != nil {
		return errState
	}
	path, err := filepath.Abs(config.path)
	if err != nil || strings.EqualFold(filepath.Dir(path), config.StateDir) || !plainPath(path, false) {
		return errPrivate
	}
	parent, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return errPrivate
	}
	checked, err := readPrivate(parent, filepath.Base(path))
	parent.Close()
	if err != nil || !bytes.Equal(checked, policy) {
		return errPrivate
	}
	value, err := machine()
	if err != nil {
		return errState
	}
	digest, err := machineDigest(value)
	if err != nil {
		return err
	}
	config.ServerURL = strings.TrimRight(config.ServerURL, "/")
	root, err := openState(config.StateDir)
	if err != nil {
		return err
	}
	defer root.Close()
	state := &externalState{machine: digest, file: identityFile}
	data, err := readPrivate(root, identityFile)
	var mac string
	if errors.Is(err, os.ErrNotExist) {
		if !absent(root, guardFile) {
			return errState
		}
		state.file = pairFile
		data, err = readPrivate(root, pairFile)
		if err != nil {
			return errState
		}
		var pair pairingInput
		if decodePrivate(data, &pair) != nil || !validToken(pair.Code) || pair.InstanceID != config.InstanceID || pair.ServerURL != config.ServerURL {
			return errState
		}
		config.EnrollmentToken = pair.Code
		mac = canonicalMAC(pair.MAC)
	} else {
		if err != nil || !absent(root, pairFile) || state.readKey(root) != nil {
			return errState
		}
		var saved identity
		if decodePrivate(data, &saved) != nil || saved.Version != 1 || saved.System != runtime.GOOS || saved.Machine != digest || saved.InstanceID != config.InstanceID || saved.ServerURL != config.ServerURL || saved.TerminalID <= 0 || !validToken(saved.Token) || saved.Receipts == nil || len(saved.Receipts) > 128 {
			return errState
		}
		if !hmac.Equal([]byte(saved.Seal), []byte(saved.seal(state.key))) {
			return errState
		}
		mac = canonicalMAC(saved.MAC)
		config.TerminalID, config.TerminalToken, config.PowerReceipts = saved.TerminalID, saved.Token, saved.Receipts
	}
	if mac == "" || config.MAC != "" && canonicalMAC(config.MAC) != mac {
		return errState
	}
	config.DeviceMAC, config.MAC = mac, mac
	state.digest = sha256.Sum256(data)
	config.state = state
	return nil
}

func absent(root *os.Root, name string) bool {
	_, err := root.Lstat(name)
	return errors.Is(err, os.ErrNotExist)
}

func (config Config) checkedState() (*os.Root, error) {
	state := config.state
	if state == nil {
		return nil, errState
	}
	root, err := openState(config.StateDir)
	if err != nil {
		return nil, err
	}
	if state.file == identityFile {
		var disk externalState
		if disk.readKey(root) != nil || disk.key != state.key {
			root.Close()
			return nil, errState
		}
	} else if !absent(root, guardFile) {
		root.Close()
		return nil, errState
	}
	data, err := readPrivate(root, state.file)
	if err != nil || sha256.Sum256(data) != state.digest || state.file == pairFile && !absent(root, identityFile) || state.file == identityFile && !absent(root, pairFile) {
		root.Close()
		return nil, errState
	}
	return root, nil
}

func (config Config) verifyExternal() error {
	root, err := config.checkedState()
	if err != nil {
		return err
	}
	defer root.Close()
	if config.TerminalToken == "" && config.EnrollmentToken == "" {
		return errState
	}
	return nil
}

func (config Config) consumePair() error {
	root, err := config.checkedState()
	if err != nil {
		return err
	}
	defer root.Close()
	if config.state.file != pairFile {
		return errState
	}
	rand.Read(config.state.key[:])
	if err := writePrivate(root, guardFile, config.state.key[:]); err != nil {
		return err
	}
	marker := []byte(`{"pending":true}`)
	if err := writePrivate(root, identityFile, marker); err != nil {
		return err
	}
	if syncState(root) != nil || root.Remove(pairFile) != nil || syncState(root) != nil {
		return errState
	}
	config.state.file = identityFile
	config.state.digest = sha256.Sum256(marker)
	return nil
}

func (config Config) saveExternal() error {
	root, err := config.checkedState()
	if err != nil {
		return err
	}
	defer root.Close()
	if config.state.file != identityFile || !validToken(config.TerminalToken) || config.TerminalID <= 0 || config.EnrollmentToken != "" {
		return errState
	}
	guard, err := root.OpenFile(guardFile, os.O_RDWR, 0)
	if err != nil {
		return errState
	}
	defer guard.Close()
	if !protected(guard, false) || lockState(guard) != nil {
		return errState
	}
	current, err := readPrivate(root, identityFile)
	if err != nil || sha256.Sum256(current) != config.state.digest {
		return errState
	}
	saved := identity{Version: 1, ServerURL: config.ServerURL, InstanceID: config.InstanceID, System: runtime.GOOS, Machine: config.state.machine, MAC: config.DeviceMAC, TerminalID: config.TerminalID, Token: config.TerminalToken, Receipts: append([]powerReceipt{}, config.PowerReceipts...)}
	saved.Seal = saved.seal(config.state.key)
	data, err := json.Marshal(saved)
	if err != nil || len(data) > stateLimit {
		return errState
	}
	temp := ".guestool-" + rand.Text()
	if err := writePrivate(root, temp, data); err != nil {
		return err
	}
	defer root.Remove(temp)
	if root.Rename(temp, identityFile) != nil || syncState(root) != nil {
		return errState
	}
	config.state.digest = sha256.Sum256(data)
	return nil
}
