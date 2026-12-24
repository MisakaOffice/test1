package defaultboot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	DefaultTimeoutMS = 3000
	EnvSize          = 1024
	EnvHeader        = "# GRUB Environment Block\n"
	ConfRelativePath = "EFI/CloudOS/defaultboot.conf"
	EnvRelativePath  = "EFI/CloudOS/defaultboot.env"
	EFIRelativePath  = "EFI/CloudOS/defaultboot.efi"
)

type Kind string

const (
	KindWindows Kind = "windows"
	KindLinux   Kind = "linux"
)

type Mode string

const (
	ModeRestore Mode = "restore"
	ModePersist Mode = "persist"
)

type Config struct {
	Kind       Kind
	InstanceID string
	PoolID     string
	Slot       string
	Mode       Mode
	TimeoutMS  uint32
	Label      string
	Cmdline    string
}

var (
	ErrInvalidFormat = errors.New("invalid default boot configuration format")
	ErrBadChecksum   = errors.New("default boot configuration checksum mismatch")
	ErrInvalidValue  = errors.New("invalid default boot configuration value")
)

func validID(id string) bool {
	if len(id) != 32 || strings.Trim(id, "0") == "" {
		return false
	}
	for _, char := range id {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

func validLabel(label string) bool {
	if len(label) == 0 || len(label) > 96 || !utf8.ValidString(label) {
		return false
	}
	for _, char := range []byte(label) {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}

func normalize(cfg Config) (Config, error) {
	cfg.InstanceID = strings.ToLower(cfg.InstanceID)
	cfg.PoolID = strings.ToLower(cfg.PoolID)
	cfg.Slot = strings.ToLower(cfg.Slot)
	if !validID(cfg.InstanceID) {
		return Config{}, fmt.Errorf("%w: instance id", ErrInvalidValue)
	}
	if cfg.TimeoutMS == 0 {
		cfg.TimeoutMS = DefaultTimeoutMS
	}
	if cfg.TimeoutMS < 100 || cfg.TimeoutMS > 10000 {
		return Config{}, fmt.Errorf("%w: timeout", ErrInvalidValue)
	}
	if !validLabel(cfg.Label) {
		return Config{}, fmt.Errorf("%w: label", ErrInvalidValue)
	}
	if cfg.Slot != "v0" && cfg.Slot != "v1" {
		return Config{}, fmt.Errorf("%w: slot", ErrInvalidValue)
	}
	switch cfg.Kind {
	case KindWindows:
		if !validID(cfg.PoolID) {
			return Config{}, fmt.Errorf("%w: pool id", ErrInvalidValue)
		}
		if cfg.Mode != ModePersist {
			return Config{}, fmt.Errorf("%w: Windows direct boot requires persist mode", ErrInvalidValue)
		}
	case KindLinux:
		if cfg.PoolID == "" {
			cfg.PoolID = strings.Repeat("0", 32)
		}
		if cfg.Mode != ModeRestore && cfg.Mode != ModePersist {
			return Config{}, fmt.Errorf("%w: mode", ErrInvalidValue)
		}
	default:
		return Config{}, fmt.Errorf("%w: kind", ErrInvalidValue)
	}
	if cfg.Cmdline != "" {
		if cfg.Kind != KindLinux || len(cfg.Cmdline) > 512 {
			return Config{}, fmt.Errorf("%w: cmdline", ErrInvalidValue)
		}
		for _, char := range []byte(cfg.Cmdline) {
			if char < 0x20 || char > 0x7e {
				return Config{}, fmt.Errorf("%w: cmdline", ErrInvalidValue)
			}
		}
	}
	return cfg, nil
}

func Render(cfg Config) ([]byte, error) {
	cfg, err := normalize(cfg)
	if err != nil {
		return nil, err
	}
	kind := string(cfg.Kind)
	slot := cfg.Slot
	if cfg.Kind == KindWindows {
		slot = strings.ToUpper(slot)
	}
	cmdline := ""
	if cfg.Cmdline != "" {
		cmdline = "cmdline=" + cfg.Cmdline + "\n"
	}
	body := fmt.Sprintf("version=1\nkind=%s\ninstance=%s\npool=%s\nslot=%s\nmode=%s\ntimeout_ms=%d\nlabel=%s\n%s",
		kind, cfg.InstanceID, cfg.PoolID, slot, cfg.Mode, cfg.TimeoutMS, cfg.Label, cmdline)
	digest := sha256.Sum256([]byte(body))
	return []byte(body + "check=" + hex.EncodeToString(digest[:]) + "\n"), nil
}

func Parse(data []byte) (Config, error) {
	if len(data) < 32 || len(data) > 2048 {
		return Config{}, ErrInvalidFormat
	}
	var cfg Config
	var seenCheck bool
	seen := map[string]bool{}
	position := 0
	for position < len(data) {
		if seenCheck {
			return Config{}, ErrInvalidFormat
		}
		end := len(data)
		if relative := bytes.IndexByte(data[position:], '\n'); relative >= 0 {
			end = position + relative
		}
		line := strings.TrimSuffix(string(data[position:end]), "\r")
		if line == "" {
			return Config{}, ErrInvalidFormat
		}
		if strings.HasPrefix(line, "check=") {
			value := line[len("check="):]
			if len(value) != 64 {
				return Config{}, ErrInvalidFormat
			}
			digest := sha256.Sum256(data[:position])
			if hex.EncodeToString(digest[:]) != value {
				return Config{}, ErrBadChecksum
			}
			seenCheck = true
		} else {
			key, value, ok := strings.Cut(line, "=")
			if !ok || key == "" || value == "" {
				return Config{}, ErrInvalidFormat
			}
			if seen[key] {
				return Config{}, ErrInvalidValue
			}
			seen[key] = true
			switch key {
			case "version":
				if value != "1" {
					return Config{}, ErrInvalidValue
				}
			case "kind":
				cfg.Kind = Kind(value)
				if cfg.Kind != KindWindows && cfg.Kind != KindLinux {
					return Config{}, ErrInvalidValue
				}
			case "instance":
				cfg.InstanceID = value
			case "pool":
				cfg.PoolID = value
			case "slot":
				cfg.Slot = strings.ToLower(value)
			case "mode":
				cfg.Mode = Mode(value)
			case "timeout_ms":
				parsed, err := strconv.ParseUint(value, 10, 32)
				if err != nil || parsed < 100 || parsed > 10000 {
					return Config{}, ErrInvalidValue
				}
				cfg.TimeoutMS = uint32(parsed)
			case "label":
				cfg.Label = value
			case "cmdline":
				cfg.Cmdline = value
			default:
				return Config{}, ErrInvalidValue
			}
		}
		position = end + 1
	}
	if !seenCheck || !seen["version"] || !seen["kind"] || !seen["instance"] || !seen["slot"] || !seen["mode"] {
		return Config{}, ErrInvalidFormat
	}
	if cfg.Label == "" {
		cfg.Label = "default system"
	}
	if cfg.TimeoutMS == 0 {
		cfg.TimeoutMS = DefaultTimeoutMS
	}
	normalized, err := normalize(cfg)
	if err != nil {
		return Config{}, err
	}
	return normalized, nil
}

func (cfg Config) WindowsLoaderPath() (string, error) {
	if cfg.Kind != KindWindows {
		return "", fmt.Errorf("%w: not a Windows target", ErrInvalidValue)
	}
	return `\EFI\CloudOS\Instances\` + cfg.PoolID + `\` + cfg.InstanceID + `\bootmgfw.efi`, nil
}

func (cfg Config) LinuxMenuID() (string, error) {
	if cfg.Kind != KindLinux {
		return "", fmt.Errorf("%w: not a Linux target", ErrInvalidValue)
	}
	return "cloudos-linux-" + cfg.InstanceID + "-" + cfg.Slot + "-" + string(cfg.Mode), nil
}

func EmptyEnv() [EnvSize]byte {
	var block [EnvSize]byte
	for index := range block {
		block[index] = '#'
	}
	copy(block[:], EnvHeader)
	return block
}

func EnvWith(key, value string) ([EnvSize]byte, error) {
	block := EmptyEnv()
	if key == "" || value == "" || len(EnvHeader)+len(key)+len(value)+2 > EnvSize {
		return block, ErrInvalidValue
	}
	for _, char := range []byte(key) {
		if !(char >= 'a' && char <= 'z' || char == '_') {
			return block, ErrInvalidValue
		}
	}
	for _, char := range []byte(value) {
		if char < 0x20 || char > 0x7e {
			return block, ErrInvalidValue
		}
	}
	copy(block[len(EnvHeader):], key+"="+value+"\n")
	return block, nil
}

func EnvValue(block []byte, key string) (string, bool) {
	if len(block) != EnvSize || !bytes.HasPrefix(block, []byte(EnvHeader)) {
		return "", false
	}
	position := len(EnvHeader)
	for position < len(block) {
		end := bytes.IndexByte(block[position:], '\n')
		if end < 0 {
			break
		}
		line := string(block[position : position+end])
		if name, value, ok := strings.Cut(line, "="); ok && name == key {
			return value, true
		}
		position += end + 1
	}
	return "", false
}
