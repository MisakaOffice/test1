package nativevhd

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"clouddesktop/guestool/internal/vhdx"
)

const maxChain = 64

type sourceImage struct {
	root      *os.Root
	cacheRoot string
	name      string
	file      *os.File
	stat      fs.FileInfo
}

func (cache *store) openSource(input string) (sourceImage, error) {
	if !filepath.IsAbs(input) {
		return sourceImage{}, errors.New("image source must be an absolute local file path")
	}
	const restricted = "source must not be in Boot, Bases, or UserData"
	if !allowedSourcePath(cache.root.Name(), filepath.Clean(input)) {
		return sourceImage{}, errors.New(restricted)
	}
	dir, err := openLocalDirectory(filepath.Dir(input))
	if err != nil {
		return sourceImage{}, err
	}
	name := filepath.Base(input)
	if !sourceComponent(name) || !allowedSourcePath(cache.root.Name(), filepath.Join(dir.Name(), name)) {
		dir.Close()
		return sourceImage{}, errors.New(restricted)
	}
	file, err := openSourceFile(dir, name)
	if err != nil {
		dir.Close()
		return sourceImage{}, err
	}
	stat, err := file.Stat()
	if err != nil {
		file.Close()
		dir.Close()
		return sourceImage{}, err
	}
	return sourceImage{root: dir, cacheRoot: cache.root.Name(), name: name, file: file, stat: stat}, nil
}

func allowedSourcePath(root, source string) bool {
	rel, err := filepath.Rel(strings.ToLower(root), strings.ToLower(source))
	if err != nil {
		return true
	}
	first, _, _ := strings.Cut(rel, string(filepath.Separator))
	return first != strings.ToLower(bootDir) && first != strings.ToLower(basesDir) && first != "userdata" && !possibleShortAlias(first)
}

func sourceComponent(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, ":\\/\x00") &&
		!strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") && !possibleShortAlias(name)
}

func openSourceFile(root *os.Root, name string) (*os.File, error) {
	parts := strings.Split(name, "/")
	dir := root
	for _, part := range parts[:len(parts)-1] {
		if !sourceComponent(part) {
			return nil, errors.New("invalid source path component")
		}
		next, err := subdirectory(dir, part, false)
		if err != nil {
			return nil, err
		}
		defer next.Close()
		dir = next
	}
	last := parts[len(parts)-1]
	if !sourceComponent(last) {
		return nil, errors.New("invalid source file name")
	}
	file, _, err := openRegular(dir, last, os.O_RDONLY, 1)
	return file, err
}

func (source sourceImage) close() {
	source.file.Close()
	source.root.Close()
}

func (source sourceImage) geometry(ctx context.Context) (size uint64, sector uint32, allocation uint64, qcow bool, err error) {
	var signature [8]byte
	if _, err := source.file.ReadAt(signature[:], 0); err != nil {
		return 0, 0, 0, false, err
	}
	switch {
	case string(signature[:4]) == "QFI\xfb":
		header, err := readQCOWHeader(source.file)
		if err != nil {
			return 0, 0, 0, false, err
		}
		blocks := divideUp(header.size, workingBlockSize) * workingBlockSize
		bat := divideUp((divideUp(header.size, workingBlockSize)+divideUp(header.size, 4<<30))*8, vhdx.MiB) * vhdx.MiB
		return header.size, 512, blocks + bat + conversionOverhead, true, ctx.Err()
	case string(signature[:]) == "vhdxfile":
		info, err := fixedInfo(ctx, source.file)
		if err != nil {
			return 0, 0, 0, false, err
		}
		return info.VirtualDiskSize, info.LogicalSectorSize, uint64(info.FileSize), false, nil
	default:
		return 0, 0, 0, false, errors.New("source is neither QCOW2 nor fixed VHDX")
	}
}

func (source sourceImage) copyFixed(ctx context.Context, dest *os.Root, name string, size int64) error {
	before, err := source.file.Stat()
	if err != nil {
		return err
	}
	if before.Size() != size || !sameSnapshot(before, source.stat) {
		return errors.New("source VHDX changed before copying")
	}
	file, err := dest.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, contextReader{ctx, source.file}, size)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	after, err := source.file.Stat()
	if err == nil && !sameSnapshot(before, after) {
		err = errors.New("source VHDX changed while copying")
	}
	return err
}

func sameSnapshot(before, after fs.FileInfo) bool {
	return os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

type qcowHeader struct {
	size    uint64
	backing string
}

func readQCOWHeader(file *os.File) (qcowHeader, error) {
	var fixed [104]byte
	bad := func(reason string) (qcowHeader, error) {
		return qcowHeader{}, fmt.Errorf("invalid QCOW2 %q: %s", file.Name(), reason)
	}
	if _, err := file.ReadAt(fixed[:], 0); err != nil || string(fixed[:4]) != "QFI\xfb" {
		return bad("missing QCOW2 header")
	}
	version, bits, size := binary.BigEndian.Uint32(fixed[4:]), binary.BigEndian.Uint32(fixed[20:]), binary.BigEndian.Uint64(fixed[24:])
	if (version != 2 && version != 3) || bits < 9 || bits > 21 || size == 0 || size > maxVirtualSize || size%512 != 0 {
		return bad("unsupported version, cluster size, or virtual geometry")
	}
	if binary.BigEndian.Uint32(fixed[32:]) != 0 || binary.BigEndian.Uint32(fixed[60:]) != 0 || binary.BigEndian.Uint64(fixed[64:]) != 0 {
		return bad("encryption and internal snapshots are not supported")
	}
	cluster := make([]byte, 1<<bits)
	if _, err := file.ReadAt(cluster, 0); err != nil {
		return bad("truncated header cluster")
	}
	start, end := uint64(72), uint64(len(cluster))
	if version == 3 {
		start = uint64(binary.BigEndian.Uint32(fixed[100:]))
		const supportedIncompatible = (1 << 3) | (1 << 4)
		if (start != 104 && start != 112) || binary.BigEndian.Uint64(fixed[72:]) & ^uint64(supportedIncompatible) != 0 ||
			binary.BigEndian.Uint64(fixed[80:]) & ^uint64(1) != 0 || binary.BigEndian.Uint64(fixed[88:]) != 0 || binary.BigEndian.Uint32(fixed[96:]) > 6 {
			return bad("dirty/corrupt, external data, or unsupported header features")
		}
	}
	header := qcowHeader{size: size}
	offset, length := binary.BigEndian.Uint64(fixed[8:]), uint64(binary.BigEndian.Uint32(fixed[16:]))
	if offset != 0 || length != 0 {
		if length == 0 || length > 1023 || offset < start || offset > end || length > end-offset {
			return bad("backing path is outside the header cluster")
		}
		header.backing, end = string(cluster[offset:offset+length]), offset
	}
	backingFormat := false
	for cursor := start; cursor < end; {
		if end-cursor < 8 {
			return bad("truncated header extension")
		}
		kind := binary.BigEndian.Uint32(cluster[cursor:])
		length := uint64(binary.BigEndian.Uint32(cluster[cursor+4:]))
		cursor += 8
		padded := (length + 7) &^ 7
		if padded > end-cursor {
			return bad("truncated extension data")
		}
		switch kind {
		case 0:
			if length != 0 {
				return bad("invalid extension terminator")
			}
			return header, nil
		case 0xe2792aca:
			if header.backing == "" || backingFormat || string(cluster[cursor:cursor+length]) != "qcow2" {
				return bad("backing format is not QCOW2")
			}
			backingFormat = true
		case 0x6803f857:
		default:
			return bad(fmt.Sprintf("unsupported header extension %#x", kind))
		}
		cursor += padded
	}
	return header, nil
}

func backingPath(current, backing string) (string, error) {
	if strings.HasPrefix(backing, "/") || strings.ContainsAny(backing, ":\\\x00") {
		return "", errors.New("QCOW2 backing path is not a confined relative local path")
	}
	parts := strings.Split(path.Dir(current), "/")
	if path.Dir(current) == "." {
		parts = nil
	}
	descended := false
	for _, part := range strings.Split(backing, "/") {
		switch part {
		case ".":
			continue
		case "..":
			if len(parts) == 0 {
				return "", errors.New("QCOW2 backing path escapes its source directory")
			}
			if descended {
				return "", errors.New("QCOW2 backing path must not cancel an intermediate directory")
			}
			parts = parts[:len(parts)-1]
		default:
			if !sourceComponent(part) {
				return "", errors.New("invalid QCOW2 backing path component")
			}
			descended = true
			parts = append(parts, part)
		}
	}
	if !descended || strings.HasSuffix(backing, "/.") {
		return "", errors.New("QCOW2 backing path must end at a file")
	}
	return strings.Join(parts, "/"), nil
}

type qcowNode struct {
	name    string
	info    fs.FileInfo
	backing string
}

func (source sourceImage) verifyChain(ctx context.Context) ([]qcowNode, error) {
	var chain []qcowNode
	var size uint64
	for name := source.name; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(chain) == maxChain {
			return nil, errors.New("QCOW2 chain exceeds its depth limit")
		}
		if !allowedSourcePath(source.cacheRoot, filepath.Join(source.root.Name(), filepath.FromSlash(name))) {
			return nil, errors.New("QCOW2 chain must not reference Boot, Bases, or UserData")
		}
		file, err := openSourceFile(source.root, name)
		if err != nil {
			return nil, err
		}
		info, statErr := file.Stat()
		header, readErr := readQCOWHeader(file)
		if err := errors.Join(statErr, readErr, file.Close()); err != nil {
			return nil, err
		}
		for _, prior := range chain {
			if os.SameFile(prior.info, info) {
				return nil, errors.New("cycle in QCOW2 backing chain")
			}
		}
		if len(chain) == 0 {
			size = header.size
			if !sameSnapshot(info, source.stat) {
				return nil, errors.New("QCOW2 source changed before conversion")
			}
		} else if header.size != size {
			return nil, errors.New("QCOW2 chain layers must have the same virtual size")
		}
		chain = append(chain, qcowNode{name, info, header.backing})
		if header.backing == "" {
			return chain, nil
		}
		name, err = backingPath(name, header.backing)
		if err != nil {
			return nil, err
		}
	}
}

func (source sourceImage) convert(ctx context.Context, output string) error {
	chain, err := source.verifyChain(ctx)
	if err != nil {
		return err
	}
	for _, node := range chain {
		data, err := runQEMU(ctx, source.root.Name(), "check", "-f", "qcow2", "--output=json", "--", "./"+node.name)
		if err != nil {
			return err
		}
		var check struct {
			Format      string `json:"format"`
			CheckErrors *int64 `json:"check-errors"`
			Corruptions int64  `json:"corruptions"`
			Leaks       int64  `json:"leaks"`
		}
		if json.Unmarshal(data, &check) != nil || check.Format != "qcow2" || check.CheckErrors == nil || *check.CheckErrors != 0 || check.Corruptions != 0 || check.Leaks != 0 {
			return fmt.Errorf("qemu-img did not report %q as clean QCOW2", node.name)
		}
	}
	if err := source.checkChainSnapshot(ctx, chain); err != nil {
		return err
	}
	if _, err := runQEMU(ctx, source.root.Name(), "convert", "-f", "qcow2", "-O", "vhdx", "-o", "subformat=fixed,block_size=2097152,block_state_zero=off", "-S", "0", "--", "./"+source.name, output); err != nil {
		return err
	}
	return source.checkChainSnapshot(ctx, chain)
}

func (source sourceImage) checkChainSnapshot(ctx context.Context, chain []qcowNode) error {
	current, err := source.verifyChain(ctx)
	if err != nil {
		return err
	}
	if len(chain) == len(current) {
		for index, prior := range chain {
			info := current[index].info
			if prior.name != current[index].name || prior.backing != current[index].backing || !sameSnapshot(prior.info, info) {
				return errors.New("QCOW2 chain changed during conversion")
			}
		}
		return nil
	}
	return errors.New("QCOW2 chain changed during conversion")
}

func runQEMU(ctx context.Context, dir string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "qemu-img", args...)
	command.Dir = dir
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("qemu-img %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return output, nil
}
