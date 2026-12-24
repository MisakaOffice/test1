package factorynative

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/vhdx"
)

var ErrDistributionUnavailable = errors.New("native image distribution target is unavailable")

const distributionReleaseOffset = 512 << 10

type DistributionState struct {
	SystemID  string
	Empty     bool
	Draft     bool
	Pending   bool
	V0Digest  string
	V1Digest  string
	V0Bytes   int64
	V1Bytes   int64
	FreeBytes uint64
	Release   *imagerelease.History
	Token     string
}

type DistributionPreview struct {
	State      DistributionState
	Action     string
	Behind     uint64
	CanInstall bool
	Token      string
	FreeBytes  uint64
	Reason     string
}

type DistributionScratch struct {
	Root      *os.Root
	Path      string
	FreeBytes uint64
	State     DistributionState
	Sources   *imagebundle.ExportRequest
}

type DistributionReceipt struct {
	SystemID     string `json:"systemId"`
	ManifestHash string `json:"manifestSha256"`
	V0Digest     string `json:"v0Digest"`
	V1Digest     string `json:"v1Digest,omitempty"`
	ReleaseID    string `json:"releaseId,omitempty"`
	Revision     uint64 `json:"revision,omitempty"`
	Bootable     bool   `json:"bootable"`
}

type DistributionUse func(DistributionScratch) error

type BlankDistributionProvision struct {
	SystemID, Name, ConfirmDiskGUID string
	BootManager, BootManagerSHA256  string
	BCDTemplate, BCDTemplateSHA256  string
}

func distributionHash(data any) string {
	encoded, _ := json.Marshal(data)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func distributionManifestHash(manifest imagebundle.Manifest) string {
	return distributionHash([]any{"cloudos/distribution-manifest/v1", manifest})
}

func validateDistributionManifest(manifest imagebundle.Manifest) error {
	if manifest.V1 != nil && manifest.DefaultSlot != imagebundle.SlotV1 {
		return errors.New("native distribution requires V1 to be selected when published")
	}
	return validateInstanceManifest(manifest)
}

func validateInstanceManifest(manifest imagebundle.Manifest) error {
	invalid := errors.New("invalid native image manifest")
	if !imagerelease.ValidSystemID(manifest.SystemID) {
		return invalid
	}
	valid := func(member imagebundle.Member, slot imagebundle.Slot, offset int64) bool {
		if member.Slot != slot || member.Offset != offset || member.Size < 4*mib || member.Size > imagebundle.MaxMemberSize || member.Size%512 != 0 ||
			member.VirtualSize < mib || member.VirtualSize > imagebundle.MaxMemberSize || member.VirtualSize%512 != 0 || !validSealGeneration(member.SHA256) {
			return false
		}
		for _, text := range []string{member.VirtualDiskID, member.DataWriteGUID, member.FileWriteGUID} {
			id, err := vhdx.ParseGUID(text)
			if err != nil || id.IsZero() || id.String() != text {
				return false
			}
		}
		return true
	}
	base, child := manifest.V0, manifest.V1
	first := int64(imagebundle.Alignment)
	if manifest.Version == imagebundle.Version {
		first = distributionReleaseOffset
	}
	if !valid(base, imagebundle.SlotV0, first) || base.ParentDataGUID != "" {
		return invalid
	}
	if child == nil {
		if manifest.Version != 1 || manifest.DefaultSlot != imagebundle.SlotV0 || manifest.Release != nil {
			return invalid
		}
		return nil
	}
	if manifest.Version != imagebundle.Version || (manifest.DefaultSlot != imagebundle.SlotV1 && manifest.DefaultSlot != imagebundle.SlotV0) || manifest.Release == nil ||
		!valid(*child, imagebundle.SlotV1, (base.Offset+base.Size+imagebundle.Alignment-1)&^(imagebundle.Alignment-1)) ||
		child.VirtualDiskID != base.VirtualDiskID || child.VirtualSize != base.VirtualSize || child.ParentDataGUID != base.DataWriteGUID ||
		child.DataWriteGUID == base.DataWriteGUID || child.FileWriteGUID == base.FileWriteGUID {
		return invalid
	}
	return matchManifestRelease(manifest)
}

// matchManifestRelease checks the manifest's release history against its own
// members. V1 is compared by file digest; V0 is compared by lineage identity
// because a compacted V0 keeps its lineage while its file digest changes.
func matchManifestRelease(manifest imagebundle.Manifest) error {
	if manifest.Release == nil || manifest.V1 == nil {
		return errors.New("release history requires V1")
	}
	if err := manifest.Release.MatchImage(manifest.SystemID, manifest.V1.SHA256); err != nil {
		return err
	}
	if head, _ := manifest.Release.Latest(); head.V0Digest != manifest.BaseIdentity() {
		return errors.New("release head does not match the V0 lineage")
	}
	return nil
}

func previewDistribution(state DistributionState, manifest imagebundle.Manifest) DistributionPreview {
	preview := DistributionPreview{State: state, Token: distributionHash([]string{"cloudos/distribution-preview/v1", state.Token, distributionManifestHash(manifest)})}
	if state.SystemID != manifest.SystemID {
		preview.Action = "unknown"
		return preview
	}
	if state.Draft || state.Pending {
		preview.Action = "busy"
		return preview
	}
	var child string
	if manifest.V1 != nil {
		child = manifest.V1.SHA256
	}
	preview.Action, preview.Behind = distributionRelation(state.V0Digest, state.V1Digest, state.Release, manifest.BaseIdentity(), child, manifest.Release)
	switch preview.Action {
	case "full", "v1", "delta", "synced":
		preview.CanInstall = true
	}
	return preview
}

func distributionRelation(localBase, localV1 string, local *imagerelease.History, remoteBase, remoteV1 string, remote *imagerelease.History) (string, uint64) {
	switch {
	case localBase != "" && localBase != remoteBase:
		return "different-base", 0
	case remoteV1 != "" && remote == nil:
		return "unknown", 0
	case localBase == "":
		return "full", 0
	case localV1 == "" && remoteV1 == "":
		return "synced", 0
	case localV1 == "":
		return "v1", 0
	case remoteV1 == "":
		return "ahead", 0
	case local == nil:
		return "unknown", 0
	}
	comparison := imagerelease.Compare(*local, *remote)
	switch comparison.Relation {
	case imagerelease.Same:
		return "synced", 0
	case imagerelease.Behind:
		return "delta", comparison.Distance
	default:
		return string(comparison.Relation), 0
	}
}

func DistributionSystemID(ctx context.Context) (string, error) {
	state, err := InspectDistribution(ctx)
	return state.SystemID, err
}
