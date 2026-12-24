package vhdxprep

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	bootDir            = `\CloudOS\Boot`
	ActivePath         = bootDir + `\active.vhdx`
	ReceiptPath        = `\CloudOS\Control\boot-receipt.json`
	OfflineReceiptPath = `\CloudOS\Control\offline-receipt.json`
	bcdPath            = `\EFI\Microsoft\Boot\BCD`
	bootmgrPath        = `\EFI\Microsoft\Boot\bootmgfw.efi`
	bootmgrID          = "9dea862c-5cdd-4e70-acc1-f32b344d4795"
)

type Operation string

const (
	Register       Operation = "register"
	ApproveOffline Operation = "approve-offline"
	Export         Operation = "export"
	ProtectFactory Operation = "protect-factory-cache"
)

type Config struct {
	DiskGUID, ESPPartUUID, CachePartUUID, WindowsPartUUID string
	ESP, Cache, Windows, BaseVersion, ConfirmDisk         string
	Apply                                                 bool
	Operation                                             Operation
	SystemID, SourceVersion, ExportName, ExportRole       string
	ExportReserveBytes                                    uint64
	FactoryProfile, ProfileSHA256, BackupDir              string
}

type Receipt struct {
	Protocol      int    `json:"protocol"`
	Ready         bool   `json:"ready"`
	ESPPartUUID   string `json:"esp_partuuid"`
	CachePartUUID string `json:"cache_partuuid"`
	BCDSHA256     string `json:"bcd_sha256"`
	BootmgfwSHA   string `json:"bootmgfw_sha256"`
	ActivePath    string `json:"active_path"`
	LoaderID      string `json:"loader_id"`
	BootSelection string `json:"boot_selection"`
}

type Result struct {
	Operation       Operation         `json:"operation"`
	DryRun          bool              `json:"dry_run"`
	DiskGUID        string            `json:"disk_guid"`
	ESPPartUUID     string            `json:"esp_partuuid"`
	CachePartUUID   string            `json:"cache_partuuid"`
	WindowsPartUUID string            `json:"windows_partuuid"`
	WindowsDiskGUID string            `json:"windows_disk_guid"`
	ActivePath      string            `json:"active_path"`
	BasePath        string            `json:"base_path"`
	ReceiptPath     string            `json:"receipt_path"`
	Receipt         *Receipt          `json:"receipt,omitempty"`
	OfflineReceipt  *OfflineReceipt   `json:"offline_receipt,omitempty"`
	ExportReceipt   *ExportReceipt    `json:"export_receipt,omitempty"`
	FactoryACL      *FactoryACLResult `json:"factory_acl,omitempty"`
}

var (
	guidPattern      = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	componentPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)
	deviceName       = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])$`)
	drivePattern     = regexp.MustCompile(`^[a-zA-Z]:$`)
	sumPattern       = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func validGUID(value string) bool {
	return guidPattern.MatchString(value) && value != "00000000-0000-0000-0000-000000000000"
}

func safeComponent(value string) bool {
	return componentPattern.MatchString(value) && !strings.HasSuffix(value, ".") && !deviceName.MatchString(strings.SplitN(value, ".", 2)[0])
}

func safeComponents(relative string) ([]string, error) {
	if len(relative) < 2 || relative[0] != '\\' || strings.ContainsAny(relative, "/:\x00*?\"<>|") {
		return nil, errors.New("expected a canonical volume-relative path")
	}
	parts := strings.Split(relative[1:], `\`)
	for _, part := range parts {
		if part == "" || strings.TrimRight(part, " .") != part || deviceName.MatchString(strings.SplitN(part, ".", 2)[0]) {
			return nil, errors.New("refusing an alias path component")
		}
	}
	return parts, nil
}

func validateConfig(config Config) (Config, error) {
	if config.Operation == ProtectFactory {
		return validateFactoryConfig(config)
	}
	if config.FactoryProfile != "" || config.ProfileSHA256 != "" || config.BackupDir != "" {
		return Config{}, errors.New("factory ACL options are only accepted by protect-factory-cache")
	}
	identities := make(map[string]bool)
	for _, identity := range []*string{&config.DiskGUID, &config.ESPPartUUID, &config.CachePartUUID, &config.WindowsPartUUID} {
		*identity = strings.ToLower(*identity)
		if !validGUID(*identity) || identities[*identity] {
			return Config{}, errors.New("disk and partition GUIDs must be distinct, nonzero and unbraced")
		}
		identities[*identity] = true
	}
	drives := make(map[string]bool)
	for _, drive := range []*string{&config.ESP, &config.Cache, &config.Windows} {
		*drive = strings.ToUpper(*drive)
		if !drivePattern.MatchString(*drive) || drives[*drive] {
			return Config{}, errors.New("ESP, cache and Windows must be distinct direct volume letters, e.g. S:")
		}
		drives[*drive] = true
	}
	if !sumPattern.MatchString(config.BaseVersion) {
		return Config{}, errors.New("--base-version must be the 64-character lowercase SHA-256 BaseKey from the CloudOS selection")
	}
	if (config.Apply && !strings.EqualFold(config.ConfirmDisk, config.DiskGUID)) || (!config.Apply && config.ConfirmDisk != "") {
		return Config{}, errors.New("writes require --apply --confirm-disk with the exact target GPT disk GUID")
	}
	if config.Operation == "" {
		config.Operation = Register
	}
	switch config.Operation {
	case Register, ApproveOffline:
		if config.SystemID != "" || config.SourceVersion != "" || config.ExportName != "" || config.ExportRole != "" || config.ExportReserveBytes != 0 {
			return Config{}, errors.New("export options are only accepted by export")
		}
	case Export:
		if !safeComponent(config.SystemID) || !safeComponent(config.SourceVersion) || !safeComponent(config.ExportName) || config.ExportRole != "admin" {
			return Config{}, errors.New("export requires a safe system ID, source version, export name and explicit --role admin")
		}
		if config.BaseVersion != fmt.Sprintf("%x", sha256.Sum256([]byte(config.SystemID+"\x00"+config.SourceVersion))) {
			return Config{}, errors.New("export's selected base key does not match its source system ID and version")
		}
		if config.ExportReserveBytes < 16<<30 {
			return Config{}, errors.New("export requires an explicit WINCACHE reserve of at least 16 GiB, plus outstanding commitments")
		}
	default:
		return Config{}, errors.New("expected register, approve-offline or export")
	}
	return config, nil
}

func baseFileName(baseKey string) string { return "base-" + baseKey + ".vhdx" }

func (config Config) basePath() string { return bootDir + `\` + baseFileName(config.BaseVersion) }

func Run(ctx context.Context, config Config) (Result, error) {
	verified, err := validateConfig(config)
	if err != nil {
		return Result{}, err
	}
	return runPlatform(ctx, verified)
}

type volumeName struct{ drive, device, guidRoot string }
type bootVolumes struct{ esp, cache, windows volumeName }

type bootTarget interface {
	beginApply() error
	hasBCD() (bool, error)
	installBootFiles(context.Context) error
	offlineBCD(context.Context, ...string) (string, error)
	bcdHash() (string, error)
	bootManagerHash() (string, error)
	backupBCD(string) error
	recheck() error
	publish(context.Context, Receipt) error
}

func register(ctx context.Context, config Config, volumes bootVolumes, target bootTarget) (*Receipt, error) {
	if !config.Apply {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := target.beginApply(); err != nil {
		return nil, err
	}
	existing, err := target.hasBCD()
	if err != nil {
		return nil, err
	}
	if !existing {
		if err := target.installBootFiles(ctx); err != nil {
			return nil, err
		}
	} else {
		sum, err := target.bcdHash()
		if err != nil {
			return nil, err
		}
		if err := target.backupBCD(sum); err != nil {
			return nil, err
		}
	}
	readBCD := func() (string, string, error) {
		before, err := target.bcdHash()
		if err != nil {
			return "", "", err
		}
		listing, err := target.offlineBCD(ctx, "/enum", "all", "/v")
		if err != nil {
			return "", "", err
		}
		after, err := target.bcdHash()
		if err != nil {
			return "", "", err
		}
		if before != after || !sumPattern.MatchString(after) {
			return "", "", errors.New("offline BCD changed during readback")
		}
		return listing, after, nil
	}
	listing, _, err := readBCD()
	if err != nil {
		return nil, err
	}
	loader, err := verifyBCD(listing, volumes, false, !existing)
	if err != nil {
		return nil, fmt.Errorf("refusing unexpected Windows Boot Manager store: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := target.recheck(); err != nil {
		return nil, err
	}
	if !existing && isImplicitBootDevice(listing) {
		if _, err := target.offlineBCD(ctx, "/set", "{"+bootmgrID+"}", "device", "partition="+volumes.esp.drive); err != nil {
			return nil, err
		}
	}
	loader = "{" + loader + "}"
	device := "vhd=[" + volumes.cache.drive + "]" + ActivePath
	for _, element := range []string{"device", "osdevice"} {
		if _, err := target.offlineBCD(ctx, "/set", loader, element, device); err != nil {
			return nil, err
		}
	}
	listing, bcdSum, err := readBCD()
	if err != nil {
		return nil, err
	}
	verifiedLoader, err := verifyBCD(listing, volumes, true, false)
	if err != nil {
		return nil, fmt.Errorf("offline BCD verification: %w", err)
	}
	if "{"+verifiedLoader+"}" != loader {
		return nil, errors.New("offline BCD selected another loader after registration")
	}
	managerSum, err := target.bootManagerHash()
	if err != nil || !sumPattern.MatchString(managerSum) {
		return nil, fmt.Errorf("cannot verify target bootmgfw.efi: %v", err)
	}
	if err := target.recheck(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	receipt := Receipt{Protocol: 1, Ready: true, ESPPartUUID: config.ESPPartUUID, CachePartUUID: config.CachePartUUID,
		BCDSHA256: bcdSum, BootmgfwSHA: managerSum, ActivePath: ActivePath, LoaderID: loader, BootSelection: "default"}
	if err := target.publish(ctx, receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}
