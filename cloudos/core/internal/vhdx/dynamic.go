package vhdx

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"

	metadata "clouddesktop/shared/vhdx"
)

func dynamicLayout(opts *CreateOptions) (blocks, payloadStart uint64, err error) {
	if opts.Parent != nil {
		return 0, 0, errors.New("a dynamic VHDX cannot have a parent")
	}
	if err := validateCreateOptions(opts); err != nil {
		return 0, 0, err
	}
	batLength := metadata.AlignUp(metadata.BatEntryCount(opts.VirtualDiskSize, opts.LogicalSectorSize, opts.BlockSize, false)*8, MiB)
	if batLength > 1<<32-MiB {
		return 0, 0, errors.New("BAT region would exceed the 4 GiB region length limit")
	}
	return metadata.CeilDiv(opts.VirtualDiskSize, uint64(opts.BlockSize)), batOffset + batLength, nil
}

// DynamicSize returns the exact file size of a dynamic VHDX that stores
// presentBlocks fully present payload blocks.
func DynamicSize(opts CreateOptions, presentBlocks uint64) (uint64, error) {
	blocks, payloadStart, err := dynamicLayout(&opts)
	if err != nil {
		return 0, err
	}
	if presentBlocks > blocks {
		return 0, errors.New("too many present VHDX payload blocks")
	}
	return payloadStart + presentBlocks*uint64(opts.BlockSize), nil
}

// WriteDynamic writes and syncs a fresh standalone dynamic VHDX (no parent,
// LeaveBlocksAllocated unset). Blocks must be strictly increasing. Read fills
// a full block (or its valid tail) and returns true to store it as
// FullyPresent or false to leave the BAT entry NotPresent, which reads as
// zero. Zero blocks are never encoded with the explicit Zero state. The file
// tail stays 1 MiB aligned. On error the caller must discard the file.
func WriteDynamic(ctx context.Context, file DifferencingFile, opts CreateOptions, blocks iter.Seq[uint64], read func(block uint64, data []byte) (bool, error)) error {
	total, nextOffset, err := dynamicLayout(&opts)
	if err != nil {
		return err
	}
	if blocks == nil || read == nil {
		return errors.New("missing VHDX block iterator or reader")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() || stat.Size() != 0 {
		return errors.New("VHDX staging output must be a fresh empty regular file")
	}
	if err := writeImageLayout(file, opts); err != nil {
		return fmt.Errorf("write VHDX layout: %w", err)
	}
	blockSize := uint64(opts.BlockSize)
	ratio := metadata.ChunkRatio(opts.LogicalSectorSize, opts.BlockSize)
	var nextIndex uint64
	var block []byte
	var entry [8]byte
	for index := range blocks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if index < nextIndex || index >= total {
			return fmt.Errorf("out-of-order or invalid VHDX payload block %d", index)
		}
		nextIndex = index + 1
		if block == nil {
			block = make([]byte, blockSize)
		}
		clear(block)
		data := block[:min(blockSize, opts.VirtualDiskSize-index*blockSize)]
		present, err := read(index, data)
		if err != nil {
			return fmt.Errorf("load VHDX payload block %d: %w", index, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !present {
			continue
		}
		for offset := uint64(0); offset < blockSize; offset += MiB {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := writeImageBytes(file, block[offset:offset+MiB], int64(nextOffset+offset)); err != nil {
				return fmt.Errorf("write VHDX payload block %d: %w", index, err)
			}
		}
		binary.LittleEndian.PutUint64(entry[:], nextOffset|PayloadBlockFullyPresent)
		nextOffset += blockSize
		if err := writeImageBytes(file, entry[:], int64(batOffset+(index+index/ratio)*8)); err != nil {
			return fmt.Errorf("write VHDX BAT block %d: %w", index, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync dynamic VHDX: %w", err)
	}
	return ctx.Err()
}
