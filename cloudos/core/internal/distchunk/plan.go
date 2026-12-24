package distchunk

import (
	"fmt"
	"math"
)

type SealedSection struct {
	SectionSource
	Digest Hash
}

type ReceivePlan struct {
	CandidateBytes int64
	JournalBytes   int64
	Sections       []SectionName
	manifest       Manifest
	sealed         [2]SealedSection
	sealedMask     byte
	placements     int
}

func PlanReceive(manifest Manifest, trustedRoot Hash, sealed ...SealedSection) (ReceivePlan, error) {
	if err := manifest.Verify(trustedRoot); err != nil {
		return ReceivePlan{}, err
	}
	plan := ReceivePlan{manifest: manifest.clone()}
	for _, source := range sealed {
		index := 0
		if source.Name == V1 {
			index = 1
		}
		if index >= len(manifest.Sections) || plan.sealed[index].Reader != nil || source.Reader == nil {
			return ReceivePlan{}, fmt.Errorf("invalid sealed source for %s", source.Name)
		}
		section := manifest.Sections[index]
		if source.Name != section.Name || source.Size != section.Size || source.Digest != section.Digest {
			return ReceivePlan{}, fmt.Errorf("%w: sealed source does not match %s", ErrIntegrity, section.Name)
		}
		plan.sealed[index] = source
		plan.sealedMask |= 1 << index
	}
	for index, section := range manifest.Sections {
		if plan.sealed[index].Reader == nil {
			if len(section.Chunks) > math.MaxInt-plan.placements {
				return ReceivePlan{}, ErrInvalidManifest
			}
			plan.placements += len(section.Chunks)
			plan.CandidateBytes += section.Size
			plan.Sections = append(plan.Sections, section.Name)
		}
	}
	plan.JournalBytes = journalHeaderSize + int64(bitmapSize(plan.placements))
	return plan, nil
}

func (plan ReceivePlan) Delta(local ...Manifest) (Delta, error) {
	if plan.manifest.Version != ManifestVersion {
		return Delta{}, ErrInvalidManifest
	}
	available, err := availableBlocks(local)
	if err != nil {
		return Delta{}, err
	}
	for index, section := range plan.manifest.Sections {
		if plan.sealed[index].Reader != nil {
			for _, chunk := range section.Chunks {
				available[chunk.Block] = true
			}
		}
	}
	return plan.manifest.delta(available, plan.sealedMask), nil
}
