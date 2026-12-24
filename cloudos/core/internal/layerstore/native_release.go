package layerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"clouddesktop/cloudos/core/internal/nativegate"
)

const releaseIndex = ".native-versions.json"

type release struct {
	Name       string `json:"name"`
	Parent     string `json:"parent"`
	Checkpoint bool   `json:"checkpoint"`
}
type nativeIndex struct {
	Protocol int       `json:"protocol"`
	Default  string    `json:"default"`
	Entries  []release `json:"entries"`
}

func (index nativeIndex) names() []string {
	names := make([]string, 0, len(index.Entries))
	for _, entry := range index.Entries {
		names = append(names, entry.Name)
	}
	return names
}
func (repo repository) nativeIndex(legacy []string) (nativeIndex, error) {
	index := nativeIndex{Protocol: 1}
	data, err := nativegate.ReadFile(filepath.Join(repo.root.Name(), releaseIndex), maxCatalogSize)
	if os.IsNotExist(err) {
		return index, nil
	}
	if err != nil {
		return index, err
	}
	if err := nativegate.StrictJSON(data, &index); err != nil {
		return index, err
	}
	if index.Protocol != 1 || len(index.Entries) == 0 {
		return index, errors.New("invalid native version catalog")
	}
	known := map[string]string{}
	for _, name := range legacy {
		known[strings.ToLower(name)] = name
	}
	for _, entry := range index.Entries {
		if !validID(entry.Name) || known[strings.ToLower(entry.Name)] != "" || known[strings.ToLower(entry.Parent)] != entry.Parent || entry.Parent == "" {
			return index, errors.New("duplicate version, missing parent or cycle in native catalog")
		}
		known[strings.ToLower(entry.Name)] = entry.Name
	}
	if index.Default != "" && known[strings.ToLower(index.Default)] != index.Default {
		return index, errors.New("invalid default native version")
	}
	return index, nil
}
func nativeImage(name string) string { return "n-" + versionStem(name) + ".qcow2" }
func (repo repository) nativeChain(legacy []string, index nativeIndex, version string, size uint64) ([]string, error) {
	byName := map[string]release{}
	for _, entry := range index.Entries {
		byName[entry.Name] = entry
	}
	var reverse []release
	for {
		entry, ok := byName[version]
		if !ok {
			break
		}
		reverse = append(reverse, entry)
		if len(reverse) > 8 {
			return nil, errors.New("native backing chain too deep")
		}
		version = entry.Parent
		if entry.Checkpoint {
			break
		}
	}
	var chain []string
	parent := ""
	if len(reverse) == 0 || !reverse[len(reverse)-1].Checkpoint {
		if !slices.Contains(legacy, version) {
			return nil, fmt.Errorf("unknown published version %q", version)
		}
		chain = append(chain, baseName)
		image := versionImage(version)
		if _, err := repo.header(image, baseName, size); err == nil {
			chain = append(chain, image)
		} else if version != initialVersion || len(legacy) != 1 || !os.IsNotExist(err) {
			return nil, err
		}
		parent = chain[len(chain)-1]
	}
	for _, entry := range slices.Backward(reverse) {
		name := nativeImage(entry.Name)
		if _, err := repo.header(name, parent, size); err != nil {
			return nil, err
		}
		chain = append(chain, name)
		parent = name
	}
	return chain, nil
}

func PublishNative(ctx context.Context, req Request, rawPath, digest string, publish bool) (_ []string, retErr error) {
	if err := validateRequest("publish", req); err != nil {
		return nil, err
	}
	if req.Version == "" || len(digest) != 64 || !filepath.IsAbs(rawPath) || filepath.Ext(rawPath) != ".raw" {
		return nil, errors.New("native release requires an explicit source version and verified regular raw export")
	}
	if err := nativegate.CheckDirectory(filepath.Dir(rawPath)); err != nil {
		return nil, err
	}
	raw, err := os.Lstat(rawPath)
	if err != nil || !raw.Mode().IsRegular() {
		return nil, errors.New("raw export is not a regular file")
	}
	source, err := os.Open(rawPath)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil || !os.SameFile(info, raw) {
		return nil, errors.New("raw export changed")
	}
	root, err := openSystem(req.SystemsDir, req.SystemID)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	unlock, err := lockStore(root, false)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, unlock()) }()
	repo := repository{root: root, qemu: execQEMU}
	legacy, err := repo.versions()
	if err != nil {
		return nil, err
	}
	index, err := repo.nativeIndex(legacy)
	if err != nil {
		return nil, err
	}
	names := append(slices.Clone(legacy), index.names()...)
	if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, req.NewVersion) }) {
		return nil, errors.New("version or snapshot name already in use")
	}
	size, err := repo.header(baseName, "", 0)
	if err != nil {
		return nil, err
	}
	if uint64(info.Size()) != size {
		return nil, errors.New("export geometry differs from source baseline")
	}
	chain, err := repo.nativeChain(legacy, index, req.Version, size)
	if err != nil {
		return nil, err
	}
	if err := repo.check(ctx, chain...); err != nil {
		return nil, err
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, cancellableReader{ctx: ctx, in: source}); err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != digest {
		return nil, errors.New("WinPE raw view SHA256 mismatch")
	}
	tx := transaction{dir: root}
	defer func() { retErr = errors.Join(retErr, tx.clean()) }()
	temp, staged, err := tx.temp()
	if err != nil {
		return nil, err
	}
	if err = temp.Close(); err != nil {
		return nil, err
	}
	parent := ""
	checkpoint := len(chain) >= 8
	if checkpoint {
		_, err = repo.qemu(ctx, root.Name(), "convert", "-f", "raw", "-O", "qcow2", "--", rawPath, staged)
	} else {
		parent = chain[len(chain)-1]
		err = repo.writeNativeDelta(ctx, &tx, source, staged, parent, size)
	}
	if err != nil {
		return nil, err
	}
	if _, err = repo.qemu(ctx, root.Name(), "compare", "-f", "raw", "-F", "qcow2", "--", rawPath, staged); err != nil {
		return nil, fmt.Errorf("independent comparison of new chain: %w", err)
	}
	after, err := os.Lstat(rawPath)
	if err != nil || !os.SameFile(info, after) || after.Size() != info.Size() || after.ModTime() != info.ModTime() {
		return nil, errors.New("source view changed during publication")
	}
	if err = repo.finishImage(ctx, &tx, staged, nativeImage(req.NewVersion), parent, size, false); err != nil {
		return nil, err
	}
	replace := len(index.Entries) > 0
	index.Entries = append(index.Entries, release{Name: req.NewVersion, Parent: req.Version, Checkpoint: checkpoint})
	if publish {
		index.Default = req.NewVersion
	}
	out, err := json.Marshal(index)
	if err != nil || len(out) > maxCatalogSize {
		return nil, errors.New("native version catalog full")
	}
	file, name, err := tx.temp()
	if err != nil {
		return nil, err
	}
	_, err = file.Write(out)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	if err = nativegate.SyncDir(root.Name()); err != nil {
		return nil, err
	}
	if err = tx.install(ctx, name, releaseIndex, replace); err != nil {
		return nil, err
	}
	tx.committed = true
	return append(names, req.NewVersion), nativegate.SyncDir(root.Name())
}

func (repo repository) writeNativeDelta(ctx context.Context, tx *transaction, source *os.File, staged, parent string, size uint64) error {
	parentFile, parentView, err := tx.temp()
	if err != nil {
		return err
	}
	if err = parentFile.Close(); err != nil {
		return err
	}
	if _, err = repo.qemu(ctx, repo.root.Name(), "convert", "-f", "qcow2", "-O", "raw", "--", parent, parentView); err != nil {
		return err
	}
	original, err := openRegular(repo.root, parentView)
	if err != nil {
		return err
	}
	defer original.Close()
	if _, err = repo.qemu(ctx, repo.root.Name(), "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", parent, "--", staged, strconv.FormatUint(size, 10)); err != nil {
		return err
	}
	const block = 64 << 10
	const chunk = 4 << 20
	left, right, zeros := make([]byte, chunk), make([]byte, chunk), make([]byte, chunk)
	scratch, scratchName, err := tx.temp()
	if err != nil {
		return err
	}
	defer scratch.Close()
	for offset := uint64(0); offset < size; {
		count := int(min(uint64(chunk), size-offset))
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := source.ReadAt(left[:count], int64(offset)); err != nil {
			return err
		}
		if _, err := original.ReadAt(right[:count], int64(offset)); err != nil {
			return err
		}
		for cursor := 0; cursor < count; {
			end := min(cursor+block, count)
			if bytes.Equal(left[cursor:end], right[cursor:end]) {
				cursor = end
				continue
			}
			start := cursor
			cursor = end
			for cursor < count {
				next := min(cursor+block, count)
				if bytes.Equal(left[cursor:next], right[cursor:next]) {
					break
				}
				cursor = next
			}
			change := left[start:cursor]
			operation := "write -q -z"
			if !bytes.Equal(change, zeros[:len(change)]) {
				if err := scratch.Truncate(0); err != nil {
					return err
				}
				if _, err := scratch.WriteAt(change, 0); err != nil {
					return err
				}
				operation = "write -q -s " + scratchName
			}
			internal := fmt.Sprintf("%s %d %d", operation, offset+uint64(start), len(change))
			cmd := exec.CommandContext(ctx, "qemu-io", "-f", "qcow2", "-c", internal, "--", staged)
			cmd.Dir = repo.root.Name()
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("write changed clusters: %w: %.250s", err, out)
			}
		}
		offset += uint64(count)
	}
	return nil
}
