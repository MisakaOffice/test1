package imagebundle

import (
	"context"
	"fmt"
	"io"
)

func DescribeSealed(ctx context.Context, request ExportRequest) (Manifest, error) {
	var manifest Manifest
	if err := validateSystem(request.SystemID, request.DefaultSlot, request.V1 != nil); err != nil {
		return manifest, err
	}
	version := legacyVersion
	if request.Release != nil {
		version = Version
	}
	firstMember, _ := manifestLayout(version)
	offset := int64(firstMember)
	sources := []Source{request.V0}
	if request.V1 != nil {
		sources = append(sources, *request.V1)
	}
	members := make([]Member, len(sources))
	readers := make([]io.ReaderAt, len(sources))
	for index, source := range sources {
		if source.Reader == nil || source.Path != "" {
			return manifest, fmt.Errorf("%w: sealed member requires a caller-owned reader", ErrFormat)
		}
		if _, err := digestBytes(source.SHA256); err != nil {
			return manifest, err
		}
		view, err := openSource(ctx, source, MaxMemberSize)
		if err != nil {
			return manifest, err
		}
		readers[index] = view.ReaderAt
		members[index] = Member{Slot: [2]Slot{SlotV0, SlotV1}[index], Offset: offset, Size: view.size, SHA256: source.SHA256}
		offset = aligned(offset + view.size)
	}
	if err := inspectMembers(readers, members, false); err != nil {
		return manifest, err
	}
	manifest = Manifest{Version: version, SystemID: request.SystemID, DefaultSlot: request.DefaultSlot, V0: members[0]}
	if len(members) == 2 {
		manifest.V1 = &members[1]
	}
	if request.Release != nil {
		history := request.Release.Clone()
		manifest.Release = &history
	}
	if err := validateManifest(manifest, offset); err != nil {
		return Manifest{}, err
	}
	return manifest, ctx.Err()
}
