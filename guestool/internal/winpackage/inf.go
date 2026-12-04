package winpackage

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var amd64Decoration = regexp.MustCompile(`^ntamd64(?:\.[0-9]*(?:\.[0-9]*(?:\.[123]?(?:\.(?:0x[0-9a-f]+|[0-9]+)?(?:\.[0-9]+)?)?)?)?)?$`)

func validateINF(data []byte) error {
	doc, err := parseINF(data)
	if err != nil {
		return err
	}
	signature, err := doc.required("version", "signature")
	if err != nil || foldINF(signature) != "$windows nt$" {
		return errors.New(`[Version] requires Signature="$Windows NT$"`)
	}
	class, err := doc.required("version", "class")
	if err != nil {
		return err
	}
	var classGUID string
	switch foldINF(class) {
	case "diskdrive":
		classGUID = "{4d36e967-e325-11ce-bfc1-08002be10318}"
	case "hdc":
		classGUID = "{4d36e96a-e325-11ce-bfc1-08002be10318}"
	case "scsiadapter":
		classGUID = "{4d36e97b-e325-11ce-bfc1-08002be10318}"
	default:
		return errors.New("[Version] requires a DiskDrive, HDC, or SCSIAdapter storage class")
	}
	if len(doc.values("version", "classguid")) != 0 {
		value, err := doc.required("version", "classguid")
		if err != nil || foldINF(value) != classGUID {
			return errors.New("[Version] ClassGuid does not match the storage class")
		}
	}
	catalogFound := false
	for _, key := range []string{"catalogfile.ntamd64", "catalogfile.nt", "catalogfile"} {
		if len(doc.values("version", key)) == 0 {
			continue
		}
		catalog, err := doc.required("version", key)
		if err != nil || foldINF(catalog) != foldINF(catName) {
			return fmt.Errorf("[Version] %s must identify %s", key, catName)
		}
		catalogFound = true
	}
	if !catalogFound {
		return fmt.Errorf("[Version] must reference %s for x64", catName)
	}
	var models []string
	seenModels := map[string]bool{}
	for _, line := range doc.sections["manufacturer"] {
		if line.key == "" || len(line.fields) == 0 || line.fields[0] == "" {
			return errors.New("invalid [Manufacturer] entry")
		}
		base, err := doc.expand(line.fields[0])
		if err != nil {
			return err
		}
		for _, field := range line.fields[1:] {
			value, err := doc.expand(field)
			if err != nil {
				return err
			}
			decoration := foldINF(value)
			if !strings.HasPrefix(decoration, "ntamd64") {
				continue
			}
			if !amd64Decoration.MatchString(decoration) || strings.HasSuffix(decoration, ".") {
				return fmt.Errorf("invalid amd64 models decoration %q", value)
			}
			section := foldINF(base) + "." + decoration
			if !seenModels[section] {
				seenModels[section] = true
				models = append(models, section)
			}
		}
	}
	if len(models) == 0 {
		return errors.New("[Manufacturer] does not reference NTamd64 models")
	}
	validated := map[string]bool{}
	for _, section := range models {
		install, err := doc.modelInstall(section)
		if err != nil {
			return err
		}
		if !validated[install] {
			if err := doc.validateInstall(install); err != nil {
				return err
			}
			validated[install] = true
		}
	}
	return doc.validateSource()
}

func (doc infDocument) modelInstall(section string) (string, error) {
	lines := doc.sections[section]
	if len(lines) != 1 || lines[0].key == "" || len(lines[0].fields) < 2 {
		return "", fmt.Errorf("[%s] requires one model for %s", section, hardwareID)
	}
	id, err := doc.expand(lines[0].fields[1])
	if err != nil || foldINF(id) != foldINF(hardwareID) {
		return "", fmt.Errorf("[%s] requires primary hardware ID %s", section, hardwareID)
	}
	base, err := doc.expand(lines[0].fields[0])
	if err != nil || base == "" {
		return "", fmt.Errorf("[%s] missing a valid DDInstall reference", section)
	}
	for _, suffix := range []string{".ntamd64", ".nt", ""} {
		name := foldINF(base) + suffix
		if _, ok := doc.sections[name]; ok {
			return name, nil
		}
	}
	return "", fmt.Errorf("[%s] DDInstall section not found", section)
}

func (doc infDocument) validateInstall(install string) error {
	services := install + ".services"
	entries := doc.values(services, "addservice")
	if len(entries) != 1 || len(entries[0]) < 3 || len(entries[0]) > 4 {
		return fmt.Errorf("[%s] requires one AddService entry", services)
	}
	name, err := doc.expand(entries[0][0])
	if err != nil || foldINF(name) != foldINF(serviceName) {
		return fmt.Errorf("[%s] must install %s", services, serviceName)
	}
	flags, err := doc.number(entries[0][1])
	if err != nil || flags&0x2 == 0 || flags&0x10 != 0 {
		return fmt.Errorf("[%s] AddService must associate the function driver and set its start type", services)
	}
	section, err := doc.expand(entries[0][2])
	if err != nil || section == "" {
		return fmt.Errorf("[%s] missing a valid service-install reference", services)
	}
	section = foldINF(section)
	for _, scope := range []string{install, install + ".hw", services, section} {
		for _, key := range []string{"include", "needs", "delservice", "delreg", "delfiles", "renfiles"} {
			if len(doc.values(scope, key)) != 0 {
				return fmt.Errorf("[%s] uses unsupported directive %s", scope, key)
			}
		}
	}
	for _, check := range []struct {
		key string
		max uint64
		min uint64
	}{
		{"servicetype", 1, 1}, {"starttype", 0, 0}, {"errorcontrol", 3, 0},
	} {
		value, err := doc.required(section, check.key)
		if err != nil {
			return err
		}
		number, err := infUint(value)
		if err != nil || number < check.min || number > check.max {
			return fmt.Errorf("[%s] invalid %s for a boot-start kernel driver", section, check.key)
		}
	}
	binary, err := doc.required(section, "servicebinary")
	if err != nil {
		return err
	}
	dirID := "12"
	switch foldINF(binary) {
	case `%12%\cloudoslayerdisk.sys`:
	case `%13%\cloudoslayerdisk.sys`:
		dirID = "13"
	default:
		return fmt.Errorf("[%s] ServiceBinary must be %%12%% or %%13%% followed by \\%s", section, sysName)
	}
	if err := doc.validateCopy(install, dirID); err != nil {
		return err
	}
	return doc.validateHandoff(section)
}

func (doc infDocument) validateCopy(install, dirID string) error {
	copyCount := 0
	for _, line := range doc.values(install, "copyfiles") {
		for _, raw := range line {
			ref, err := doc.expand(raw)
			if err != nil {
				return err
			}
			ref = foldINF(ref)
			destination := "defaultdestdir"
			if file, direct := strings.CutPrefix(ref, "@"); direct {
				if file != foldINF(sysName) {
					return fmt.Errorf("[%s] CopyFiles must copy %s", install, sysName)
				}
			} else {
				entries := doc.sections[ref]
				if len(entries) != 1 || entries[0].key != "" || len(entries[0].fields) == 0 || len(entries[0].fields) > 4 {
					return fmt.Errorf("[%s] requires one driver copy entry", ref)
				}
				for index, field := range entries[0].fields[:min(len(entries[0].fields), 3)] {
					file, err := doc.expand(field)
					if err != nil || (index == 0 || file != "") && (index == 2 || foldINF(file) != foldINF(sysName)) {
						return fmt.Errorf("[%s] requires identical source and destination %s", ref, sysName)
					}
				}
				if len(entries[0].fields) == 4 && entries[0].fields[3] != "" {
					flags, err := doc.number(entries[0].fields[3])
					if err != nil || flags&0x400 != 0 {
						return fmt.Errorf("[%s] driver copy must not be replace-only", ref)
					}
				}
				if len(doc.values("destinationdirs", ref)) != 0 {
					destination = ref
				}
			}
			value, err := doc.required("destinationdirs", destination)
			if err != nil || value != dirID {
				return errors.New("CopyFiles destination must match the ServiceBinary DIRID with no subdirectory")
			}
			copyCount++
		}
	}
	if copyCount != 1 {
		return fmt.Errorf("[%s] must copy exactly %s", install, sysName)
	}
	return nil
}

func (doc infDocument) validateSource() error {
	file := foldINF(sysName)
	files := doc.platformValues("sourcedisksfiles", file)
	if len(files) == 0 {
		if _, generic := doc.sections["sourcedisksfiles"]; generic {
			return fmt.Errorf("[SourceDisksFiles] must describe %s", sysName)
		}
		if _, amd64 := doc.sections["sourcedisksfiles.amd64"]; amd64 {
			return fmt.Errorf("[SourceDisksFiles.amd64] must describe %s", sysName)
		}
		return nil
	}
	if len(files) != 1 || len(files[0]) > 3 {
		return fmt.Errorf("invalid SourceDisksFiles entry for %s", sysName)
	}
	disk, err := doc.expand(files[0][0])
	if _, numberErr := infUint(disk); err != nil || numberErr != nil {
		return fmt.Errorf("invalid source disk for %s", sysName)
	}
	if len(files[0]) > 1 && files[0][1] != "" {
		return fmt.Errorf("%s must be sourced from the package root", sysName)
	}
	disks := doc.platformValues("sourcedisksnames", foldINF(disk))
	if len(disks) != 1 || disks[0][0] == "" || len(disks[0]) > 6 {
		return fmt.Errorf("missing or invalid SourceDisksNames entry for disk %s", disk)
	}
	for _, index := range []int{1, 3, 4, 5} {
		if index < len(disks[0]) && disks[0][index] != "" {
			return fmt.Errorf("disk %s must not require a subdirectory, tag file, or archive", disk)
		}
	}
	return nil
}

func (doc infDocument) platformValues(section, key string) [][]string {
	if values := doc.values(section+".amd64", key); len(values) != 0 {
		return values
	}
	return doc.values(section, key)
}

func (doc infDocument) validateHandoff(service string) error {
	entries := 0
	for _, line := range doc.values(service, "addreg") {
		for _, raw := range line {
			ref, err := doc.expand(raw)
			if err != nil {
				return err
			}
			lines, ok := doc.sections[foldINF(ref)]
			if !ok || len(lines) == 0 {
				return fmt.Errorf("[%s] AddReg section %q is missing or empty", service, ref)
			}
			for _, entry := range lines {
				if entry.key != "" {
					return fmt.Errorf("[%s] expected AddReg entries", ref)
				}
				if len(entry.fields) < 3 {
					continue
				}
				root, rootErr := doc.expand(entry.fields[0])
				key, keyErr := doc.expand(entry.fields[1])
				name, nameErr := doc.expand(entry.fields[2])
				if err := errors.Join(rootErr, keyErr, nameErr); err != nil {
					return err
				}
				if foldINF(root) != "hkr" || key != strings.Trim(key, `\`) {
					return fmt.Errorf("[%s] service registry entries must be relative to HKR", ref)
				}
				if key == "" {
					switch foldINF(name) {
					case "start", "startoverride", "type", "imagepath", "errorcontrol", "group", "tag", "bootflags":
						return fmt.Errorf("[%s] AddReg must not override service setting %s", ref, name)
					}
				}
				if foldINF(key) == "startoverride" {
					return fmt.Errorf("[%s] AddReg must not override service start behavior", ref)
				}
				if foldINF(key) != "parameters" || foldINF(name) != "handoffpartition" {
					continue
				}
				if len(entry.fields) > 5 {
					return errors.New(`invalid AddReg entry for Parameters\HandoffPartition`)
				}
				if len(entry.fields) >= 4 && entry.fields[3] != "" {
					flags, err := doc.number(entry.fields[3])
					if err != nil || flags&^uint64(0x2) != 0 {
						return errors.New(`Parameters\HandoffPartition must be a REG_SZ value`)
					}
				}
				entries++
			}
		}
	}
	if entries != 1 {
		return errors.New(`service AddReg must define exactly one HKR,Parameters,HandoffPartition value`)
	}
	return nil
}

func (doc infDocument) number(value string) (uint64, error) {
	expanded, err := doc.expand(value)
	if err != nil {
		return 0, err
	}
	return infUint(expanded)
}
