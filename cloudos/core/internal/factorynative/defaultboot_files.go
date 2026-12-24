package factorynative

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/defaultboot"
)

func temporaryESPName(name string) (string, error) {
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return name + ".tmp-" + hex.EncodeToString(nonce[:]), nil
}

func writeESPFileAtomic(root *os.Root, name string, data []byte) error {
	if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
		return err
	}
	temp, err := temporaryESPName(name)
	if err != nil {
		return err
	}
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	count, writeErr := file.Write(data)
	if writeErr == nil && count != len(data) {
		writeErr = errors.New("short ESP file write")
	}
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		_ = root.Remove(temp)
		return err
	}
	if err := root.Rename(temp, name); err != nil {
		_ = root.Remove(temp)
		return err
	}
	return nil
}

func writeDefaultBootFiles(root *os.Root, cfg defaultboot.Config, data []byte) error {
	env := defaultboot.EmptyEnv()
	if err := writeESPFileAtomic(root, defaultboot.EnvRelativePath, env[:]); err != nil {
		return err
	}
	if err := writeESPFileAtomic(root, defaultboot.ConfRelativePath, data); err != nil {
		return err
	}
	keep := ""
	if cfg.Kind == defaultboot.KindLinux {
		keep = cfg.InstanceID
	}
	return pruneStagedLinuxBoot(root, keep)
}

func removeESPFile(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func clearDefaultBootFiles(root *os.Root) error {
	return errors.Join(
		removeESPFile(root, defaultboot.ConfRelativePath),
		removeESPFile(root, defaultboot.EnvRelativePath),
		pruneStagedLinuxBoot(root, ""),
	)
}

func pruneStagedLinuxBoot(root *os.Root, keepInstanceID string) error {
	directory, err := root.OpenFile("EFI/CloudOS/Instances", os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == keepInstanceID || !p3InstanceID.MatchString(entry.Name()) || strings.Trim(entry.Name(), "0") == "" {
			continue
		}
		if err := root.RemoveAll(path.Join("EFI/CloudOS/Instances", entry.Name(), "linux")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func retryBootESPWrite(ctx context.Context, attempt func() error, active func() bool, yield func() error, normalWait, prewarmWait, poll time.Duration) error {
	now := time.Now()
	normalDeadline := now.Add(normalWait)
	prewarmDeadline := now.Add(prewarmWait)
	for {
		err := attempt()
		if err == nil || !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		deadline := normalDeadline
		if active() {
			deadline = prewarmDeadline
			if yieldErr := yield(); yieldErr != nil {
				return errors.Join(err, yieldErr)
			}
		}
		if time.Now().After(deadline) {
			return err
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}
