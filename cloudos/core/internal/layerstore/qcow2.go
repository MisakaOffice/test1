package layerstore

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

type qemuRunner func(ctx context.Context, dir string, args ...string) ([]byte, error)

func execQEMU(ctx context.Context, dir string, args ...string) ([]byte, error) {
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

func (repo repository) header(name, expectedParent string, expectedSize uint64) (uint64, error) {
	file, err := openRegular(repo.root, name)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	invalid := func(reason string) (uint64, error) {
		return 0, fmt.Errorf("invalid qcow2 %q: %s", name, reason)
	}
	var fixed [72]byte
	if _, err := file.ReadAt(fixed[:], 0); err != nil || string(fixed[:4]) != "QFI\xfb" {
		return invalid("missing qcow2 header")
	}
	version := binary.BigEndian.Uint32(fixed[4:])
	bits := binary.BigEndian.Uint32(fixed[20:])
	size := binary.BigEndian.Uint64(fixed[24:])
	if (version != 2 && version != 3) || bits < 9 || bits > 21 || size == 0 || size > 1<<63-1 || size%512 != 0 {
		return invalid("unsupported version, cluster size, or virtual size")
	}
	if expectedSize != 0 && size != expectedSize {
		return invalid("virtual size differs from its parent")
	}
	if binary.BigEndian.Uint32(fixed[32:]) != 0 || binary.BigEndian.Uint32(fixed[60:]) != 0 || binary.BigEndian.Uint64(fixed[64:]) != 0 {
		return invalid("encryption or internal snapshots are not supported")
	}
	cluster := make([]byte, 1<<bits)
	if _, err := file.ReadAt(cluster, 0); err != nil {
		return invalid("truncated header cluster")
	}
	headerEnd := uint64(len(fixed))
	if version == 3 {
		headerEnd = uint64(binary.BigEndian.Uint32(cluster[100:]))
		if headerEnd < 104 || headerEnd > uint64(len(cluster)) || headerEnd%8 != 0 ||
			binary.BigEndian.Uint64(cluster[72:]) != 0 || binary.BigEndian.Uint64(cluster[80:]) & ^uint64(1) != 0 ||
			binary.BigEndian.Uint64(cluster[88:]) != 0 || binary.BigEndian.Uint32(cluster[96:]) > 6 ||
			(headerEnd > 104 && cluster[104] != 0) {
			return invalid("unsupported qcow2 feature or header length")
		}
	}
	backingOffset := binary.BigEndian.Uint64(fixed[8:])
	backingSize := uint64(binary.BigEndian.Uint32(fixed[16:]))
	extensionsEnd := uint64(len(cluster))
	if expectedParent == "" {
		if backingOffset != 0 || backingSize != 0 {
			return invalid("baseline must have no backing file")
		}
	} else {
		if backingSize != uint64(len(expectedParent)) || backingOffset < headerEnd || backingOffset > extensionsEnd || backingSize > extensionsEnd-backingOffset ||
			string(cluster[backingOffset:backingOffset+backingSize]) != expectedParent {
			return invalid(fmt.Sprintf("expected backing basename %q", expectedParent))
		}
		extensionsEnd = backingOffset
	}
	foundFormat := false
	for cursor := headerEnd; cursor < extensionsEnd; {
		if extensionsEnd-cursor < 8 {
			return invalid("truncated header extension")
		}
		kind := binary.BigEndian.Uint32(cluster[cursor:])
		length := uint64(binary.BigEndian.Uint32(cluster[cursor+4:]))
		cursor += 8
		padded := (length + 7) &^ 7
		if padded > extensionsEnd-cursor {
			return invalid("truncated header extension data")
		}
		switch kind {
		case 0:
			if length != 0 {
				return invalid("malformed extension terminator")
			}
			return size, nil
		case 0xe2792aca:
			if expectedParent == "" || foundFormat || string(cluster[cursor:cursor+length]) != "qcow2" {
				return invalid("backing format is not qcow2")
			}
			foundFormat = true
		case 0x6803f857:
		default:
			return invalid(fmt.Sprintf("unsupported header extension %#x", kind))
		}
		cursor += padded
	}
	return size, nil
}

func (repo repository) check(ctx context.Context, names ...string) error {
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		output, err := repo.qemu(ctx, repo.root.Name(), "check", "-f", "qcow2", "--output=json", "--", name)
		if err != nil {
			return fmt.Errorf("check %q: %w", name, err)
		}
		var result struct {
			Format      string `json:"format"`
			CheckErrors *int64 `json:"check-errors"`
			Corruptions int64  `json:"corruptions"`
			Leaks       int64  `json:"leaks"`
			Compressed  int64  `json:"compressed-clusters"`
		}
		if err := json.Unmarshal(output, &result); err != nil {
			return fmt.Errorf("check %q returned invalid JSON: %w", name, err)
		}
		if result.Format != "qcow2" || result.CheckErrors == nil || *result.CheckErrors != 0 || result.Corruptions != 0 || result.Leaks != 0 || result.Compressed != 0 {
			return fmt.Errorf("%q is not a clean, uncompressed qcow2 image", name)
		}
	}
	return nil
}

func (repo repository) newOverlay(ctx context.Context, tx *transaction, final, parent string, size uint64, replace bool) error {
	file, name, err := tx.temp()
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	options := "compat=1.1,backing_file=" + parent + ",backing_fmt=qcow2"
	if _, err := repo.qemu(ctx, repo.root.Name(), "create", "-q", "-f", "qcow2", "-o", options, "--", name, strconv.FormatUint(size, 10)); err != nil {
		return err
	}
	return repo.finishImage(ctx, tx, name, final, parent, size, replace)
}

func (repo repository) finishImage(ctx context.Context, tx *transaction, staged, final, parent string, size uint64, replace bool) error {
	if _, err := repo.header(staged, parent, size); err != nil {
		return err
	}
	if err := repo.check(ctx, staged); err != nil {
		return err
	}
	return tx.install(ctx, staged, final, replace)
}
