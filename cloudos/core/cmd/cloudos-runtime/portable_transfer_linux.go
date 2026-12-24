package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

func portableRead(ctx context.Context, req portableRequest) (any, error) {
	switch req.Operation {
	case "devices":
		volumes, err := cloudosruntime.ListPortableDevices(ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"devices": volumes}, nil
	case "list":
		files, err := cloudosruntime.ListPortableFiles(ctx, req.Device)
		if err != nil {
			return nil, err
		}
		if files == nil {
			files = []cloudosruntime.PortableFile{}
		}
		return map[string]any{"files": files}, nil
	case "preview":
		var result factorynative.PortablePreview
		err := cloudosruntime.WithPortablePreviewInput(ctx, req.Device, req.File, func(data io.ReaderAt, size int64) error {
			manifest, err := imagebundle.Preview(ctx, imagebundle.Source{Reader: data, Size: size}, imagebundle.Options{})
			if err != nil {
				return err
			}
			result, err = factorynative.PreviewPortableInstall(ctx, req.System, req.Device+":"+req.File, manifest)
			return err
		})
		return result, err
	default:
		return nil, errNativeArguments
	}
}

func portableTransfer(ctx context.Context, req portableRequest, progress func(string, int64, int64)) error {
	options := imagebundle.Options{QEMUImg: "/usr/bin/qemu-img", Progress: func(phase imagebundle.Stage, done, total int64) { progress(string(phase), done, total) }}
	switch req.Operation {
	case "export":
		return factorynative.PortableExport(ctx, req.System, func(source imagebundle.ExportRequest) error {
			bytes := source.V0.Size
			if source.V1 != nil {
				bytes += source.V1.Size
			}
			if bytes <= 0 || bytes > imagebundle.MaxRawSize {
				return errors.New("源系统映像超过支持范围")
			}
			maxBytes := bytes + bytes/32 + (16 << 20)
			var nonce [5]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				return err
			}
			name := "CloudOS-" + time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(nonce[:]) + ".cloudos.qcow2"
			source.Options = options
			return cloudosruntime.WithPortableOutput(ctx, req.Device, name, maxBytes, func(dest string) error { _, err := imagebundle.Export(ctx, dest, source); return err })
		})
	case "import":
		return cloudosruntime.WithPortableInput(ctx, req.Device, req.File, func(reader io.ReaderAt, size int64) error {
			input := imagebundle.Source{Reader: reader, Size: size}
			manifest, err := imagebundle.Preview(ctx, input, options)
			if err != nil {
				return err
			}
			return factorynative.InstallPortable(ctx, req.System, req.Device+":"+req.File, req.Token, manifest, func(base, child io.Writer) error {
				return imagebundle.ExtractTo(ctx, input, manifest, base, child, options)
			})
		})
	default:
		return errNativeArguments
	}
}
