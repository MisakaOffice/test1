package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

var mediaName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.cloudos\.qcow2$`)
var reservedName = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])\.`)

func regular(path string) (*os.File, int64, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if !stat.Mode().IsRegular() || stat.Size() == 0 {
		return nil, 0, fmt.Errorf("expected a nonempty regular file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(stat, opened) || stat.Size() != opened.Size() {
		file.Close()
		return nil, 0, errors.New("input changed before open")
	}
	return file, stat.Size(), nil
}

func verify(ctx context.Context, file *os.File, size int64, info linuxbundle.Info) error {
	targets := make([]io.Writer, len(info.Manifest.Members))
	for index := range targets {
		targets[index] = io.Discard
	}
	return linuxbundle.ExtractTo(ctx, file, size, info.Digest, targets)
}

func report(out io.Writer, info linuxbundle.Info, whole string, size int64, verified bool) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(struct {
		Info     linuxbundle.Manifest `json:"manifest"`
		Digest   string               `json:"manifestSHA256"`
		Whole    string               `json:"fileSHA256,omitempty"`
		Size     int64                `json:"fileBytes"`
		Verified bool                 `json:"verified"`
	}{info.Manifest, info.HexDigest(), whole, size, verified})
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: cloudos-linux-bundle pack|inspect [options]")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "inspect":
		check := flags.Bool("verify", false, "hash all member bytes without extracting to disk (not trust approval)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 1 {
			return errors.New("inspect [-verify] PACKAGE")
		}
		file, size, err := regular(flags.Arg(0))
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := linuxbundle.Preview(ctx, file, size)
		if err != nil {
			return err
		}
		if *check {
			if err = verify(ctx, file, size, info); err != nil {
				return err
			}
		}
		return report(out, info, "", size, *check)
	case "pack":
		var release linuxbundle.Release
		flags.StringVar(&release.SystemID, "system", "", "system ID")
		flags.StringVar(&release.LineageID, "lineage", "", "32 lowercase hex lineage ID")
		flags.Uint64Var(&release.Revision, "revision", 1, "release revision")
		flags.StringVar(&release.ParentSHA256, "parent", "", "approved parent manifest digest (revision > 1)")
		base := flags.String("v0", "", "directory containing kernel, initrd, root.ext4")
		revision := flags.String("v1", "", "optional complete V1 directory")
		v0Initrd := flags.String("v0-initrd", "", "use this V0 initrd instead of the one in -v0")
		destination := flags.String("out", "", "new *.cloudos.qcow2 on local staging volume")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		name := filepath.Base(*destination)
		if flags.NArg() != 0 || *base == "" || !mediaName.MatchString(name) || reservedName.MatchString(name) {
			return errors.New("pack requires -v0 and a portable -out NAME.cloudos.qcow2")
		}
		if _, err := os.Lstat(*destination); !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				return os.ErrExist
			}
			return err
		}
		var inputs []linuxbundle.Input
		for index, dir := range []string{*base, *revision} {
			if dir == "" {
				continue
			}
			for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
				path := filepath.Join(dir, kind)
				if index == 0 && kind == "initrd" && *v0Initrd != "" {
					path = *v0Initrd
				}
				file, size, err := regular(path)
				if err != nil {
					return err
				}
				defer file.Close()
				inputs = append(inputs, linuxbundle.Input{Slot: []string{"V0", "V1"}[index], Kind: kind, Size: size, Reader: file})
			}
		}
		dir := filepath.Dir(*destination)
		stage, err := os.CreateTemp(dir, ".linuxbundle-stage-*")
		if err != nil {
			return err
		}
		defer os.Remove(stage.Name())
		defer stage.Close()
		hash := sha256.New()
		info, err := linuxbundle.PackIn(ctx, dir, io.MultiWriter(stage, hash), linuxbundle.QCOW2, release, inputs)
		if err != nil {
			return err
		}
		if err = stage.Sync(); err != nil {
			return err
		}
		stat, err := stage.Stat()
		if err != nil {
			return err
		}
		if err = verify(ctx, stage, stat.Size(), info); err != nil {
			return err
		}
		if err = stage.Close(); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = os.Link(stage.Name(), *destination); err != nil {
			return fmt.Errorf("publish without replacement (stage on a filesystem supporting hard links): %w", err)
		}
		return report(out, info, hex.EncodeToString(hash.Sum(nil)), stat.Size(), true)
	default:
		return errors.New("only pack and inspect are supported")
	}
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
