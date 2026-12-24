package layerboot

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
)

const systemID = "demo"

var imageBasename = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,119}\.qcow2$`)

func localFixtureChain(dir, image string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var chain []string
	for {
		if len(chain) == 3 || !imageBasename.MatchString(image) || slices.Contains(chain, image) {
			return nil, fmt.Errorf("unsafe or unexpected fixture chain: %q → %q", chain, image)
		}
		chain = append(chain, image)
		parent, err := fixtureBacking(root, image)
		if err != nil {
			return nil, fmt.Errorf("fixture %q: %w", image, err)
		}
		if parent == "" {
			return chain, nil
		}
		image = parent
	}
}

func fixtureBacking(root *os.Root, image string) (string, error) {
	entry, err := root.Lstat(image)
	if err != nil {
		return "", err
	}
	if !entry.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular local file")
	}
	file, err := root.Open(image)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(entry, opened) {
		return "", fmt.Errorf("fixture changed while opening")
	}
	var header [104]byte
	if _, err := file.ReadAt(header[:], 0); err != nil {
		return "", err
	}
	version := binary.BigEndian.Uint32(header[4:8])
	bits := binary.BigEndian.Uint32(header[20:24])
	if string(header[:4]) != "QFI\xfb" || (version != 2 && version != 3) || bits < 9 || bits > 21 {
		return "", fmt.Errorf("not an ordinary qcow2 v2/v3 header")
	}
	if version == 3 && binary.BigEndian.Uint64(header[72:80]) != 0 {
		return "", fmt.Errorf("incompatible features (including external data files) are not fixture-safe")
	}
	offset := binary.BigEndian.Uint64(header[8:16])
	size := binary.BigEndian.Uint32(header[16:20])
	if offset == 0 && size == 0 {
		return "", nil
	}
	headerSize := uint64(72)
	if version == 3 {
		headerSize = 104
	}
	clusterSize := uint64(1) << bits
	if offset < headerSize || offset >= clusterSize || size == 0 || size > 127 || uint64(size) > clusterSize-offset {
		return "", fmt.Errorf("invalid backing filename bounds")
	}
	backing := make([]byte, size)
	if _, err := file.ReadAt(backing, int64(offset)); err != nil {
		return "", err
	}
	return string(backing), nil
}

type layerResult struct {
	SystemID string   `json:"system_id"`
	Versions []string `json:"versions"`
	Version  string   `json:"version"`
	Role     string   `json:"role"`
	Image    string   `json:"image"`
}

type layerEnvelope struct {
	Protocol int          `json:"protocol"`
	OK       bool         `json:"ok"`
	Command  string       `json:"command"`
	Result   *layerResult `json:"result"`
	Error    *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeLayerResult(output []byte, command string) (layerResult, error) {
	var reply layerEnvelope
	if err := json.Unmarshal(output, &reply); err != nil {
		return layerResult{}, err
	}
	if reply.Protocol != 1 || !reply.OK || reply.Command != command || reply.Result == nil || reply.Error != nil || reply.Result.SystemID != systemID {
		return layerResult{}, fmt.Errorf("unexpected response for %s: %s", command, output)
	}
	result := *reply.Result
	if result.Version == "" || !slices.Contains(result.Versions, result.Version) ||
		(result.Role != "admin" && result.Role != "guest" && result.Role != "user") ||
		(result.Image == "" && (command == "layer-prepare" || command == "layer-reset")) ||
		(result.Image != "" && !imageBasename.MatchString(result.Image)) {
		return layerResult{}, fmt.Errorf("invalid layer metadata for %s: %s", command, output)
	}
	return result, nil
}
