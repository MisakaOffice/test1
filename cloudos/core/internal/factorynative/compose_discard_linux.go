package factorynative

import (
	"context"
	"errors"
	"io"
)

func prepareCompositionDiscard(ctx context.Context, image *diskImage) error {
	if !hasDiscardedBlocks(image) {
		return nil
	}
	part, _, err := windowsVolume(image)
	if err != nil {
		return err
	}
	start, size := part.first*image.sector, part.count*image.sector
	var boot [512]byte
	if err = readAt(image, boot[:], start); err != nil {
		return err
	}
	sector := uint64(le.Uint16(boot[11:]))
	per := uint64(boot[13])
	sectors := le.Uint64(boot[40:])
	if sector != image.sector || per == 0 || per > 128 || per&(per-1) != 0 || sectors == 0 || sectors > part.count {
		return errors.New("unsupported NTFS geometry for discarded-cluster proof")
	}
	clusters := sectors / per
	bytes := (clusters + 7) / 8
	if bytes == 0 || bytes > 32*mib {
		return errors.New("invalid NTFS allocation bitmap length")
	}
	var bitmap []byte
	err = withReadOnlyNBD(ctx, io.NewSectionReader(image, int64(start), int64(size)), image.sector, func(device string) error {
		var err error
		bitmap, err = runTool(ctx, "/usr/bin/ntfscat", int(bytes)+8, "--inode", "6", device)
		return err
	})
	if err != nil {
		return err
	}
	if uint64(len(bitmap)) < bytes || uint64(len(bitmap)) > (bytes+7)&^uint64(7) {
		return errors.New("incomplete NTFS allocation bitmap; discarded sectors cannot be verified")
	}
	proof := &ntfsDiscardProof{start: start, size: clusters * per * sector, cluster: per * sector, bitmap: bitmap}
	for disk := image; disk != nil; disk = disk.parent {
		disk.discardProof = proof
	}
	return nil
}
