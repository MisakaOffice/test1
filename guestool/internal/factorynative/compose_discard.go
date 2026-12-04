package factorynative

type ntfsDiscardProof struct {
	start, size, cluster uint64
	bitmap               []byte
}

func (proof *ntfsDiscardProof) free(position, length uint64) bool {
	if proof == nil || proof.cluster == 0 || length == 0 || position < proof.start {
		return false
	}
	offset := position - proof.start
	if offset >= proof.size || length > proof.size-offset {
		return false
	}
	first, end := offset/proof.cluster, (offset+length-1)/proof.cluster+1
	if (end+7)/8 > uint64(len(proof.bitmap)) {
		return false
	}
	for first < end && first%8 != 0 {
		if proof.bitmap[first/8]&(1<<(first%8)) != 0 {
			return false
		}
		first++
	}
	whole := end / 8
	if first/8 < whole {
		if !allBytes(proof.bitmap[first/8:whole], 0) {
			return false
		}
		first = whole * 8
	}
	for first < end {
		if proof.bitmap[first/8]&(1<<(first%8)) != 0 {
			return false
		}
		first++
	}
	return true
}

func hasDiscardedBlocks(image *diskImage) bool {
	for disk := image; disk != nil; disk = disk.parent {
		for _, entry := range disk.bat {
			if entry&7 == 1 || entry&7 == 3 {
				return true
			}
		}
	}
	return false
}
