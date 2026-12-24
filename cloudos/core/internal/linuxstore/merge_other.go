//go:build !linux

package linuxstore

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func defaultPlatformMerger() RootMerger {
	return TarRootMerger{}
}

func isOverlayWhiteout(_ fs.FileInfo) bool {
	return false
}

func isOpaqueDir(path string, _ fs.FileInfo) (bool, error) {
	if _, err := os.Lstat(filepath.Join(path, ".wh..wh..opq")); err == nil {
		return true, nil
	}
	if sidecar, err := readSidecarXattrs(path); err == nil && sidecar["trusted.overlay.opaque"] == "y" {
		return true, nil
	}
	return false, nil
}

func hardlinkKey(_ fs.FileInfo) (uint64, bool) {
	return 0, false
}

func copySpecialNode(src, dst string, info fs.FileInfo) error {
	return copyOverlayFile(src, dst, info)
}

func copyOwnership(_ fs.FileInfo, _ string) error {
	return nil
}

func copyXattrs(src, dst string) error {
	sidecar, err := readSidecarXattrs(src)
	if err != nil || len(sidecar) == 0 {
		return nil
	}
	filtered := map[string]string{}
	for k, v := range sidecar {
		if !strings.HasPrefix(k, "trusted.overlay.") {
			filtered[k] = v
		}
	}
	if len(filtered) == 0 {
		return nil
	}
	raw, err := json.Marshal(filtered)
	if err != nil {
		return err
	}
	return os.WriteFile(dst+".cloudos-xattr", raw, 0600)
}

func readPortableXattrs(path string) (map[string]string, error) {
	sidecar, err := readSidecarXattrs(path)
	if err != nil || len(sidecar) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for k, v := range sidecar {
		if !strings.HasPrefix(k, "trusted.overlay.") {
			out["SCHILY.xattr."+k] = v
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func writePortableXattrs(path string, pax map[string]string) error {
	out := map[string]string{}
	for k, v := range pax {
		if name, ok := strings.CutPrefix(k, "SCHILY.xattr."); ok {
			out[name] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return os.WriteFile(path+".cloudos-xattr", raw, 0600)
}

func readSidecarXattrs(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path + ".cloudos-xattr")
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}
