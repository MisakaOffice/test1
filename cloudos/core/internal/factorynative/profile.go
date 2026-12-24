package factorynative

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	profilePath = "/etc/tci/factory-native.json"
	mib         = 1 << 20
	baseName    = "base.vhdx"
	activeName  = "active.vhdx"
	blankName   = "blank.vhdx"
)

var (
	le       = binary.LittleEndian
	be       = binary.BigEndian
	systemID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type profile struct {
	systemID, name            string
	machine, disk, esp, cache vhdx.GUID
	base, blank               [sha256.Size]byte
}

type Enrollment struct {
	MachineUUID, DiskGUID, ESPPartUUID, CachePartUUID string
	BaseSHA256, BlankSHA256                           [sha256.Size]byte
}

func ParseEnrollment(data []byte) (Enrollment, error) {
	registered, err := parseProfile(data)
	if err != nil {
		return Enrollment{}, err
	}
	return Enrollment{strings.ToLower(registered.machine.String()), strings.ToLower(registered.disk.String()),
		strings.ToLower(registered.esp.String()), strings.ToLower(registered.cache.String()), registered.base, registered.blank}, nil
}

func parseProfile(data []byte) (profile, error) {
	var result profile
	if !utf8.Valid(data) || len(data) > 8192 {
		return result, errors.New("invalid factory profile encoding or length")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return result, errors.New("factory profile must be a JSON object")
	}
	var version int
	fields := map[string]any{
		"schemaVersion": &version, "systemId": &result.systemID, "name": &result.name,
	}
	guids := map[string]*vhdx.GUID{"machineUuid": &result.machine, "diskGuid": &result.disk, "espPartUuid": &result.esp, "cachePartUuid": &result.cache}
	digests := map[string]*[sha256.Size]byte{"baseSha256": &result.base, "blankSha256": &result.blank}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return result, fmt.Errorf("invalid or duplicate factory profile field %q", key)
		}
		seen[key] = true
		if field := fields[key]; field != nil {
			if err := decoder.Decode(field); err != nil {
				return result, fmt.Errorf("factory profile %s: %w", key, err)
			}
			continue
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			return result, fmt.Errorf("factory profile %s: %w", key, err)
		}
		if guid := guids[key]; guid != nil {
			id, err := vhdx.ParseGUID(value)
			if err != nil || !strings.EqualFold(value, id.String()) || id.IsZero() || allBytes(id[:], 0xff) {
				return result, fmt.Errorf("invalid factory profile GUID %s", key)
			}
			*guid = id
		} else if digest := digests[key]; digest != nil {
			decoded, err := hex.DecodeString(value)
			if err != nil || len(decoded) != sha256.Size || allBytes(decoded, 0) {
				return result, fmt.Errorf("invalid factory profile SHA-256 %s", key)
			}
			copy(digest[:], decoded)
		} else {
			return result, fmt.Errorf("unknown factory profile field %q", key)
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return result, errors.New("incomplete factory profile")
	}
	if _, err := decoder.Token(); err != io.EOF || len(seen) != len(fields)+len(guids)+len(digests) || version != 1 {
		return result, errors.New("factory profile must contain exactly the schemaVersion 1 fields")
	}
	if !systemID.MatchString(result.systemID) || result.name == "" || len(result.name) > 256 || strings.TrimSpace(result.name) != result.name ||
		strings.ContainsRune(result.name, utf8.RuneError) || strings.ContainsFunc(result.name, unicode.IsControl) || result.base == result.blank ||
		result.disk == result.esp || result.disk == result.cache || result.esp == result.cache {
		return result, errors.New("invalid factory profile identity, name or hashes")
	}
	return result, nil
}

func allBytes(data []byte, value byte) bool {
	for _, current := range data {
		if current != value {
			return false
		}
	}
	return true
}
