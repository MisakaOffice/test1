package vhdx

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"

	metadata "clouddesktop/shared/vhdx"
)

type DifferencingFile interface {
	imageLayoutFile
	Stat() (os.FileInfo, error)
	Sync() error
}

func differencingLayout(opts *CreateOptions) (blocks, payloadStart uint64, err error) {
	if opts.Parent == nil {
		return 0, 0, errors.New("a parent is required to write a differencing VHDX")
	}
	if err := validateCreateOptions(opts); err != nil {
		return 0, 0, err
	}
	batLength := metadata.AlignUp(metadata.BatEntryCount(opts.VirtualDiskSize, opts.LogicalSectorSize, opts.BlockSize, true)*8, MiB)
	if batLength > 1<<32-MiB {
		return 0, 0, errors.New("BAT region would exceed the 4 GiB region length limit")
	}
	return metadata.CeilDiv(opts.VirtualDiskSize, uint64(opts.BlockSize)), batOffset + batLength, nil
}

// DifferencingSize returns a conservative file-size bound before any candidate
// blocks are dropped as unchanged or encoded as explicit zeroes.
func DifferencingSize(opts CreateOptions, candidateBlocks uint64) (uint64, error) {
	blocks, payloadStart, err := differencingLayout(&opts)
	if err != nil {
		return 0, err
	}
	if candidateBlocks > blocks {
		return 0, errors.New("too many candidate VHDX payload blocks")
	}
	return payloadStart + candidateBlocks*uint64(opts.BlockSize), nil
}

// WriteDifferencing writes and syncs a fresh staging file. Candidates must be
// strictly increasing. Read supplies a full effective block (or its valid
// tail), returning false to inherit and true to override, even if all zero.
// On error the caller must discard the incomplete file.
func WriteDifferencing(ctx context.Context, file DifferencingFile, opts CreateOptions, candidates iter.Seq[uint64], read func(uint64, []byte) (bool, error)) error {
	blocks, nextOffset, err := differencingLayout(&opts)
	if err != nil {
		return err
	}
	if candidates == nil || read == nil {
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
	for index := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		if index < nextIndex || index >= blocks {
			return fmt.Errorf("out-of-order or invalid VHDX payload block %d", index)
		}
		nextIndex = index + 1
		if block == nil {
			block = make([]byte, blockSize)
		}
		clear(block)
		data := block[:min(blockSize, opts.VirtualDiskSize-index*blockSize)]
		changed, err := read(index, data)
		if err != nil {
			return fmt.Errorf("load VHDX payload block %d: %w", index, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !changed {
			continue
		}
		state := uint64(PayloadBlockZero)
		if !zeroPayload(data) {
			for offset := uint64(0); offset < blockSize; offset += MiB {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := writeImageBytes(file, block[offset:offset+MiB], int64(nextOffset+offset)); err != nil {
					return fmt.Errorf("write VHDX payload block %d: %w", index, err)
				}
			}
			state = nextOffset | PayloadBlockFullyPresent
			nextOffset += blockSize
		}
		binary.LittleEndian.PutUint64(entry[:], state)
		if err := writeImageBytes(file, entry[:], int64(batOffset+(index+index/ratio)*8)); err != nil {
			return fmt.Errorf("write VHDX BAT block %d: %w", index, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync VHDX composition: %w", err)
	}
	return ctx.Err()
}

func zeroPayload(data []byte) bool {
	var zero [4096]byte
	for len(data) != 0 {
		length := min(len(data), len(zero))
		if !bytes.Equal(data[:length], zero[:length]) {
			return false
		}
		data = data[length:]
	}
	return true
}

func writeImageBytes(file io.WriterAt, data []byte, offset int64) error {
	count, err := file.WriteAt(data, offset)
	if err == nil && count != len(data) {
		return io.ErrShortWrite
	}
	return err
}
