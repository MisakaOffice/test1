package factorynative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

func checkNTFSDevice(ctx context.Context, registered profile, device string, identity ntfsIdentity, logBudget uint64) (uint16, error) {
	const cat = "/usr/bin/ntfscat"
	if err := probeFS(ctx, device, "ntfs", identity.label); err != nil {
		return 0, err
	}
	return verifyNTFS(registered, identity, ntfsReader{
		probe: func() error {
			_, err := runTool(ctx, "/usr/bin/ntfs-3g.probe", 4096, "--readonly", device)
			return err
		},
		info: func() ([]byte, error) {
			return runTool(ctx, "/usr/bin/ntfsinfo", 128<<10, "--mft", device)
		},
		list: func() ([]byte, error) {
			return runTool(ctx, "/usr/bin/ntfsls", 1<<20, "--all", "--system", "--path", "/", device)
		},
		hiber: func(name string) ([]byte, error) {
			return readNTFSPrefix(ctx, cat, 4096, 0, 0, device, "/"+name)
		},
		journal: func() (journalRead, error) {
			info, err := runTool(ctx, "/usr/bin/ntfsinfo", 128<<10, "--inode", "2", device)
			if err != nil {
				return journalRead{}, err
			}
			size, err := logDataSize(info)
			if err != nil {
				return journalRead{}, err
			}
			prefix, err := readNTFSPrefix(ctx, cat, logPrefixBytes, size, logBudget, "--inode", "2", device)
			return journalRead{prefix, size, err == nil && allBytes(prefix, 0xff)}, err
		},
	})
}

func logDataSize(info []byte) (uint64, error) {
	var dataAttribute bool
	var values []string
	for _, line := range strings.Split(string(info), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Dumping attribute ") {
			dataAttribute = strings.HasPrefix(line, "Dumping attribute $DATA (")
			continue
		}
		if !dataAttribute {
			continue
		}
		if text, ok := strings.CutPrefix(line, "Data size:"); ok {
			fields := strings.Fields(text)
			if len(fields) > 0 {
				values = append(values, fields[0])
			}
		}
	}
	if len(values) != 1 {
		return 0, errors.New("could not determine the exact $LogFile data size")
	}
	size, err := strconv.ParseUint(values[0], 10, 64)
	if err != nil || size < logPrefixBytes || size > logMaxBytes {
		return 0, fmt.Errorf("unsupported $LogFile size %q", values[0])
	}
	return size, nil
}

func readNTFSPrefix(ctx context.Context, tool string, count int, journalSize, journalBudget uint64, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	command := systemCommand(ctx, tool, args...)
	stderr := &boundedOutput{limit: 2048}
	command.Stderr = stderr
	pipe, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := command.Start(); err != nil {
		return nil, errors.Join(err, pipe.Close())
	}
	prefix := make([]byte, count)
	_, readErr := io.ReadFull(pipe, prefix)
	fullRead := readErr == nil && journalSize != 0 && allBytes(prefix, 0xff)
	if fullRead {
		readErr = checkJournalReadBudget(prefix, journalSize, journalBudget)
		if readErr == nil {
			readErr = checkEmptyLogTail(pipe, journalSize-uint64(count))
		}
	}
	var deliberatelyKilled bool
	if !fullRead || readErr != nil {
		killErr := command.Process.Kill()
		deliberatelyKilled = killErr == nil
		if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			readErr = errors.Join(readErr, killErr)
			_ = pipe.Close()
		}
	}
	waitErr := command.Wait()
	if readErr != nil || ctx.Err() != nil || (!deliberatelyKilled && waitErr != nil) || stderr.Len() != 0 {
		return nil, fmt.Errorf("ntfscat %v: %w %.600s", args, errors.Join(readErr, ctx.Err(), waitErr), stderr.String())
	}
	return prefix, nil
}

func checkEmptyLogTail(reader io.Reader, remaining uint64) error {
	buffer := make([]byte, logPrefixBytes)
	for remaining > 0 {
		chunk := buffer[:min(uint64(len(buffer)), remaining)]
		if _, err := io.ReadFull(reader, chunk); err != nil || !allBytes(chunk, 0xff) {
			return fmt.Errorf("NTFS journal is not entirely FF or was truncated: %v", err)
		}
		remaining -= uint64(len(chunk))
	}
	if extra, err := io.ReadAll(io.LimitReader(reader, 1)); err != nil || !bytes.Equal(extra, nil) {
		return fmt.Errorf("NTFS journal exceeds its reported size: %v", err)
	}
	return nil
}
