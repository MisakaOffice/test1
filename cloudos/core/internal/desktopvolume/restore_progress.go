package desktopvolume

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"

	"clouddesktop/cloudos/core/internal/desktop/snapshotprogress"
)

type restoreProgress func(phase string, done, total int64)

func (progress restoreProgress) forPhase(phase string) func(int64, int64) {
	if progress == nil {
		return nil
	}
	return func(done, total int64) { progress(phase, done, total) }
}

func (progress restoreProgress) track(phase string, output io.Writer, size int64) io.Writer {
	return snapshotprogress.Track(output, size, progress.forPhase(phase))
}

func (progress restoreProgress) finishPhase(phase string, total int64) {
	if progress != nil {
		progress(phase, total, total)
	}
}

func finishRestore(ctx context.Context, target io.ReaderAt, size int64, digest [32]byte, progress restoreProgress, flush, probe func() error) error {
	if progress != nil {
		progress("flush", 0, 1)
	}
	if err := flush(); err != nil {
		return err
	}
	progress.finishPhase("flush", 1)
	readback := sha256.New()
	if _, err := copyBounded(ctx, progress.track("readback", readback, size), io.NewSectionReader(target, 0, size), size); err != nil {
		return err
	}
	if !bytes.Equal(readback.Sum(nil), digest[:]) {
		return errors.New("restored C: failed SHA-256 readback")
	}
	if err := probe(); err != nil {
		return err
	}
	progress.finishPhase("readback", size)
	return nil
}
