package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

func stageVersionTemplate(ctx context.Context, root *os.Root, name string, source io.ReaderAt, size int64, digest [32]byte) error {
	if !generatedWorkingFile.MatchString(name) || !strings.HasPrefix(name, "stage-") || size < 1 || size > maxTemplate || digest == [32]byte{} {
		return errors.New("untrusted version staging target or template size")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	target := struct{ io.Writer }{file}
	n, err := io.CopyBuffer(target, contextualReader{ctx, io.NewSectionReader(source, 0, size)}, make([]byte, min(size, mib)))
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil || n != size {
		return fmt.Errorf("cannot stage exact published blank template (%d/%d): %v", n, size, err)
	}
	_, err = verifyReplacement(ctx, root, name, size, digest)
	return err
}
