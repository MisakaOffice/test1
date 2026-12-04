package winprovision

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

var packageNames = []string{"CloudOSLayerDisk.inf", "CloudOSLayerDisk.sys", "CloudOSLayerDisk.cat"}
var guidText = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Request struct {
	Root, Package, ESP, ConfirmRoot string
	Apply                           bool
}

type Result struct {
	Status        string `json:"status"`
	ESP           string `json:"handoff_partition"`
	PackageStatus string `json:"package_status"`
	BootNext      bool   `json:"boot_next"`
	WindowsReady  bool   `json:"windows_ready"`
}

type qualification struct {
	verified bool
	status   string
}

type environment struct {
	verify func(context.Context, string) (qualification, error)
	guard  func(context.Context, string) error
	run    func(context.Context, string, ...string) (string, error)
}

func systemHive(root string) (string, error) {
	path := filepath.Join(root, "Windows", "System32", "config", "SYSTEM")
	for entry := path; ; entry = filepath.Dir(entry) {
		info, err := os.Lstat(entry)
		if err != nil {
			return "", err
		}
		if info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || (entry == path && !info.Mode().IsRegular()) || (entry != path && !info.IsDir()) {
			return "", fmt.Errorf("target contains a linked or unexpected entry: %s", entry)
		}
		if entry == filepath.Dir(entry) {
			break
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	var header [4]byte
	if _, err = io.ReadFull(file, header[:]); err != nil || string(header[:]) != "regf" || info.Size() < 4096 {
		return "", errors.New("target is not an offline Windows SYSTEM hive")
	}
	return path, nil
}

func stagePackage(source, destination string) error {
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range packageNames {
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		const maxFile = 64 << 20
		if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxFile {
			return fmt.Errorf("unexpected package file %s", name)
		}
		if err := func() error {
			input, err := root.Open(name)
			if err != nil {
				return err
			}
			defer input.Close()
			opened, err := input.Stat()
			if err != nil || !os.SameFile(info, opened) {
				return errors.New("package changed during staging")
			}
			output, err := os.OpenFile(filepath.Join(destination, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return err
			}
			written, copyErr := io.Copy(output, io.LimitReader(input, info.Size()+1))
			err = errors.Join(copyErr, output.Close())
			if err == nil && written != info.Size() {
				err = io.ErrUnexpectedEOF
			}
			return err
		}(); err != nil {
			return err
		}
	}
	return nil
}

func registryNumber(out, name string) (int, error) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || !strings.EqualFold(fields[0], name) || fields[1] != "REG_DWORD" {
			continue
		}
		number, err := strconv.ParseUint(fields[2], 0, 16)
		if err == nil {
			return int(number), nil
		}
	}
	return 0, fmt.Errorf("invalid offline DWORD %s", name)
}

func provision(ctx context.Context, req Request, env environment) (result Result, retErr error) {
	result.Status = "blocked"
	req.ESP = strings.ToLower(req.ESP)
	result.ESP = req.ESP
	if !guidText.MatchString(req.ESP) || req.ESP == "00000000-0000-0000-0000-000000000000" {
		return result, errors.New("expected the dedicated ESP GPT partition GUID")
	}
	if !filepath.IsAbs(req.Root) || filepath.Clean(req.Root) != req.Root || !filepath.IsAbs(req.Package) || filepath.Clean(req.Package) != req.Package {
		return result, errors.New("target and package must be absolute canonical paths")
	}
	if (req.Apply && req.ConfirmRoot != req.Root) || (!req.Apply && req.ConfirmRoot != "") {
		return result, errors.New("apply requires exact target confirmation")
	}
	if err := env.guard(ctx, req.Root); err != nil {
		return result, err
	}
	hive, err := systemHive(req.Root)
	if err != nil {
		return result, err
	}
	folder := req.Package
	if req.Apply {
		folder, err = os.MkdirTemp("", "cloudos-verified-driver-")
		if err != nil {
			return result, err
		}
		defer func() { retErr = errors.Join(retErr, os.RemoveAll(folder)) }()
		if err = stagePackage(req.Package, folder); err != nil {
			return result, err
		}
	}
	pack, err := env.verify(ctx, folder)
	result.PackageStatus = pack.status
	if err != nil {
		return result, err
	}
	if !pack.verified {
		return result, fmt.Errorf("kernel signature and catalog membership not verified: %s", pack.status)
	}
	if !req.Apply {
		result.Status = "preview"
		return result, nil
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	result.Status = "partial"
	if _, err = env.run(ctx, "dism.exe", "/English", "/Image:"+req.Root, "/Add-Driver", "/Driver:"+filepath.Join(folder, packageNames[0])); err != nil {
		return result, err
	}
	key := `HKLM\CloudOSOffline_` + rand.Text()
	if _, err = env.run(ctx, "reg.exe", "load", key, hive); err != nil {
		return result, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, closeErr := env.run(cleanup, "reg.exe", "unload", key)
		if closeErr != nil {
			result.Status = "partial"
			retErr = errors.Join(retErr, fmt.Errorf("offline hive %s not unloaded: %w", key, closeErr))
		}
	}()
	var sets []int
	for _, value := range []string{"Current", "Default"} {
		out, err := env.run(ctx, "reg.exe", "query", key+`\Select`, "/v", value)
		if err != nil {
			return result, err
		}
		number, err := registryNumber(out, value)
		if err != nil {
			return result, err
		}
		if number < 1 || number > 999 {
			return result, fmt.Errorf("offline Select\\%s outside valid control set range", value)
		}
		if !slices.Contains(sets, number) {
			sets = append(sets, number)
		}
	}
	sort.Ints(sets)
	for _, number := range sets {
		path := fmt.Sprintf(`%s\ControlSet%03d\Services\CloudOSLayerDisk`, key, number)
		output, err := env.run(ctx, "reg.exe", "query", path, "/v", "Start")
		if err != nil {
			return result, err
		}
		start, err := registryNumber(output, "Start")
		if err != nil || start != 0 {
			return result, fmt.Errorf("DISM did not install a boot-start CloudOSLayerDisk service in ControlSet%03d", number)
		}
	}
	for _, number := range sets {
		path := fmt.Sprintf(`%s\ControlSet%03d\Services\CloudOSLayerDisk\Parameters`, key, number)
		if _, err := env.run(ctx, "reg.exe", "add", path, "/v", "HandoffPartition", "/t", "REG_SZ", "/d", req.ESP, "/f"); err != nil {
			return result, err
		}
	}
	result.Status = "offline-serviced"
	return result, nil
}
