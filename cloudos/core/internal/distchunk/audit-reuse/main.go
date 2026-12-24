package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/imagerelease"
)

type observation struct {
	Disk      string `json:"disk"`
	Published *struct {
		Size   int64  `json:"bytes"`
		SHA256 string `json:"catalogDigest"`
	} `json:"published"`
	Release *imagerelease.History `json:"release"`
}

type blockStats struct {
	Blocks              int      `json:"blocks"`
	ZeroBytes           int64    `json:"zeroBytes"`
	OldMatchedBytes     int64    `json:"oldMatchedBytes"`
	RepeatedTargetBytes int64    `json:"repeatedTargetBytes"`
	DownloadBytes       int64    `json:"downloadBytes"`
	OldMatchRate        *float64 `json:"oldMatchRateNonzero,omitempty"`
}

type extraReader struct {
	reader io.Reader
	offset int64
	block  []byte
	fixed  []distchunk.Chunk
}

func (input *extraReader) ReadAt(output []byte, offset int64) (int, error) {
	if offset != input.offset {
		return 0, errors.New("audit only permits a sequential pass")
	}
	count, err := io.ReadFull(input.reader, output)
	input.offset += int64(count)
	for remaining := output[:count]; len(remaining) != 0; {
		size := min(len(remaining), distchunk.TargetChunkSize-len(input.block))
		input.block = append(input.block, remaining[:size]...)
		remaining = remaining[size:]
		if len(input.block) == distchunk.TargetChunkSize {
			input.flush()
		}
	}
	return count, err
}

func (input *extraReader) flush() {
	if len(input.block) == 0 {
		return
	}
	zero := true
	for _, value := range input.block {
		if value != 0 {
			zero = false
			break
		}
	}
	input.fixed = append(input.fixed, distchunk.Chunk{Block: distchunk.Block{Hash: sha256.Sum256(input.block), Length: int64(len(input.block))}, Zero: zero})
	input.block = input.block[:0]
}

func compareBlocks(old, target []distchunk.Chunk) blockStats {
	previous, sent := make(map[distchunk.Block]bool), make(map[distchunk.Block]bool)
	for _, chunk := range old {
		previous[chunk.Block] = true
	}
	stats := blockStats{Blocks: len(target)}
	for _, chunk := range target {
		switch {
		case chunk.Zero:
			stats.ZeroBytes += chunk.Length
		case previous[chunk.Block]:
			stats.OldMatchedBytes += chunk.Length
		case sent[chunk.Block]:
			stats.RepeatedTargetBytes += chunk.Length
		default:
			stats.DownloadBytes += chunk.Length
			sent[chunk.Block] = true
		}
	}
	if total := stats.OldMatchedBytes + stats.DownloadBytes + stats.RepeatedTargetBytes; old != nil && total != 0 {
		rate := float64(stats.OldMatchedBytes) / float64(total)
		stats.OldMatchRate = &rate
	}
	return stats
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 1 || len(args) > 2 || len(args) == 2 && args[0] == args[1] {
		return errors.New("usage (from cloudos/core): go run ./internal/distchunk/audit-reuse <older-backup> [<newer-backup>]")
	}
	arguments := []string{"-B", filepath.Join("..", "tests", "landist_reuse_readonly.py"), "--stream"}
	for _, name := range args {
		arguments = append(arguments, "--backup", name)
	}
	command := exec.CommandContext(ctx, "python", arguments...)
	command.Stderr = os.Stderr
	pipe, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	source := bufio.NewReaderSize(pipe, 512<<10)
	header, err := source.ReadSlice('\n')
	if err != nil {
		return errors.New("offline reader did not provide an eligible sample; no reuse rate reported")
	}
	var metadata []observation
	if json.Unmarshal(header, &metadata) != nil || len(metadata) != len(args) {
		return errors.New("invalid offline reader header")
	}
	var sections [2]distchunk.Section
	var fixed [2][]distchunk.Chunk
	for ordinal, item := range metadata {
		if item.Published == nil || item.Published.Size <= 0 || item.Published.SHA256 == "" {
			return errors.New("missing authenticated published disk artifact")
		}
		input := &extraReader{reader: source, block: make([]byte, 0, distchunk.TargetChunkSize)}
		sections[ordinal], err = distchunk.BuildSection(ctx, distchunk.SectionSource{Name: distchunk.V1, Size: item.Published.Size, Reader: input})
		if err != nil || sections[ordinal].Digest.String() != item.Published.SHA256 {
			return errors.Join(errors.New("published VHDX digest mismatch or read failure"), err)
		}
		input.flush()
		fixed[ordinal] = input.fixed
	}
	if _, err := source.ReadByte(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing bytes from offline reader")
	}
	if err := command.Wait(); err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	if len(metadata) == 1 {
		return encoder.Encode(map[string]any{"sources": metadata, "comparison": "single published sample; no inter-release reuse rate",
			"fixed1MiB": compareBlocks(nil, fixed[0]), "contentDefined": compareBlocks(nil, sections[0].Chunks)})
	}
	if bytes.Equal(sections[0].Digest[:], sections[1].Digest[:]) {
		return errors.New("the two backups contain the same published VHDX; not an independent comparison")
	}
	adjacent := false
	if prior, next := metadata[0].Release, metadata[1].Release; prior != nil && next != nil {
		relation := imagerelease.Compare(*prior, *next)
		adjacent = relation.Relation == imagerelease.Behind && relation.Distance == 1
	}
	return encoder.Encode(map[string]any{"sources": metadata, "adjacentReleases": adjacent,
		"fixed1MiB": compareBlocks(fixed[0], fixed[1]), "contentDefined": compareBlocks(sections[0].Chunks, sections[1].Chunks)})
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
