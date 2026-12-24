package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	size, err := strconv.ParseInt(os.Args[1], 10, 64)
	if err != nil || size < 1 {
		panic("invalid fixture size")
	}
	file, err := os.Open("/dev/sr0")
	if err != nil {
		panic(err)
	}
	defer file.Close()
	source := imagebundle.Source{Reader: io.NewSectionReader(file, 0, size), Size: size}
	options := imagebundle.Options{}
	manifest, err := imagebundle.Preview(ctx, source, options)
	if err != nil {
		panic(err)
	}
	if manifest.Release == nil {
		panic("missing release")
	}
	head, ok := manifest.Release.Latest()
	if !ok || head.Revision != 3 || head.ID != "cb8e003afd4638fd5635e7eb739c326f567c6d9e2c49a6f4d063ff80f5c60cfd" {
		panic("unexpected release")
	}
	preview, err := factorynative.PreviewPortableInstall(ctx, "win10-ltsc", "stage2-readonly", manifest)
	if err != nil || !preview.CanInstall {
		panic(fmt.Sprintf("preview: %v %s", err, preview.Reason))
	}
	err = factorynative.InstallPortable(ctx, "win10-ltsc", "stage2-readonly", preview.Token, manifest, func(base, child io.Writer) error {
		return imagebundle.ExtractTo(ctx, source, manifest, base, child, options)
	})
	if err != nil {
		panic(err)
	}
	fmt.Printf("IMPORT_OK %s r%d\n", head.ID, head.Revision)
}
