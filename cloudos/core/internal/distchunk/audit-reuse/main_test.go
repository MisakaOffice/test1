package main

import (
	"testing"

	"clouddesktop/cloudos/core/internal/distchunk"
)

func TestReuseBreaksOutPreviousBytesTargetDuplicatesAndZeros(t *testing.T) {
	chunk := func(text string, zero bool) distchunk.Chunk {
		return distchunk.Chunk{Block: distchunk.Block{Hash: distchunk.Sum([]byte(text)), Length: int64(len(text))}, Zero: zero}
	}
	prior, missing, zeros := chunk("prior", false), chunk("abc", false), chunk("\x00\x00", true)
	stats := compareBlocks([]distchunk.Chunk{prior}, []distchunk.Chunk{missing, prior, missing, zeros})
	if stats.OldMatchedBytes != 5 || stats.RepeatedTargetBytes != 3 || stats.DownloadBytes != 3 || stats.ZeroBytes != 2 {
		t.Fatalf("incorrect placement accounting: %+v", stats)
	}
}
