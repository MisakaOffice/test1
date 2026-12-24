package lanservice

import (
	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
)

type Backend interface {
	Inspect(context.Context) (factorynative.DistributionState, error)
	Export(context.Context, func(imagebundle.Manifest, imagebundle.ExportRequest) error) error
	Preview(context.Context, imagebundle.Manifest) (factorynative.DistributionPreview, error)
	Stage(context.Context, imagebundle.Manifest, string, factorynative.DistributionUse) error
	Install(context.Context, imagebundle.Manifest, string) (factorynative.DistributionReceipt, error)
	Register(context.Context, string, *imagerelease.History) error
}
type Config struct {
	Backend      Backend
	LinuxBackend func(instance string) Backend
	Name         string
	Port         int
	Interfaces   func() ([]lancontrol.Interface, error)
	Prefix       func(string, netip.Addr) (netip.Prefix, error)
	Authorize    func(string, string) error
	CacheDir     string
	WrapHandlers func(distnet.Handlers) distnet.Handlers
}
type brief struct {
	System   string `json:"system"`
	Base     string `json:"base"`
	Child    string `json:"child,omitempty"`
	Head     string `json:"head,omitempty"`
	Line     string `json:"line,omitempty"`
	Revision uint64 `json:"revision"`
	Busy     bool   `json:"busy,omitempty"`
	Empty    bool   `json:"empty,omitempty"`
}

type publicSummary struct {
	brief
	Free uint64 `json:"freeBytes,omitempty"`
}

func summarize(state factorynative.DistributionState) brief {
	out := brief{System: state.SystemID, Base: state.V0Digest, Child: state.V1Digest, Busy: state.Draft || state.Pending, Empty: state.Empty}
	if state.Release != nil {
		if rec, ok := state.Release.Latest(); ok {
			out.Head, out.Line, out.Revision = rec.ID, rec.LineageID, rec.Revision
		}
	}
	return out
}

type previewInfo struct {
	Target     brief  `json:"target"`
	BaseBytes  int64  `json:"baseBytes"`
	ChildBytes int64  `json:"childBytes"`
	Topology   string `json:"topology"`
}

func (p previewInfo) valid() bool {
	return imagerelease.ValidSystemID(p.Target.System) && p.Target.Base != "" && p.BaseBytes > 0 && p.BaseBytes <= imagebundle.MaxMemberSize && p.ChildBytes >= 0 && p.ChildBytes <= imagebundle.MaxMemberSize && p.BaseBytes+p.ChildBytes <= imagebundle.MaxRawSize && (p.Target.Child == "") == (p.ChildBytes == 0) && (p.Topology == "p2p" || p.Topology == "chain")
}

type delivery struct {
	Version  int                  `json:"version"`
	Image    imagebundle.Manifest `json:"image"`
	Chunks   distchunk.Manifest   `json:"chunks"`
	Topology string               `json:"topology"`
	Roster   []distnet.Peer       `json:"roster"`
}

func imageSummary(m imagebundle.Manifest) brief {
	state := factorynative.DistributionState{SystemID: m.SystemID, V0Digest: m.BaseIdentity(), Release: m.Release}
	if m.V1 != nil {
		state.V1Digest = m.V1.SHA256
	}
	return summarize(state)
}

const NewLinuxDestination = ":linux-new"

func decision(local brief, target previewInfo, history *imagerelease.History) (action string, behind uint64, total int64) {
	remote := target.Target
	if local.System == NewLinuxDestination {
		raw, linux := strings.CutPrefix(remote.System, "linux-")
		if !local.Empty || local.Base != "" || !linux || !imagerelease.ValidSystemID(raw) || !imagerelease.ValidSystemID(remote.System) {
			return "blocked", 0, 0
		}
		local.System = remote.System
	}
	switch {
	case local.Busy || remote.Busy || remote.System == "" || local.System != remote.System:
		return "blocked", 0, 0
	case local.Base != "" && local.Base != remote.Base:
		return "base-mismatch", 0, 0
	case remote.Child != "" && remote.Head == "":
		return "legacy", 0, 0
	case local.Empty && local.Base == "":
		return "full", 0, target.BaseBytes + target.ChildBytes
	case local.Base == "":
		return "blocked", 0, 0
	case local.Child == "" && remote.Child == "":
		return "up-to-date", 0, 0
	case local.Child == "":
		return "v1-only", 0, target.ChildBytes
	case remote.Child == "":
		return "ahead", 0, 0
	case local.Head == "" && local.Child == remote.Child:
		return "adopt", 0, 0
	case local.Head == "":
		return "legacy", 0, 0
	case local.Head == remote.Head && local.Child == remote.Child:
		return "up-to-date", 0, 0
	case local.Line != remote.Line:
		return "conflict", 0, 0
	case local.Revision > remote.Revision:
		return "ahead", 0, 0
	case local.Revision == remote.Revision:
		return "conflict", 0, 0
	}
	if history != nil && (local.Revision == 0 || local.Revision > uint64(len(history.Records)) || history.Records[local.Revision-1].ID != local.Head) {
		return "conflict", 0, 0
	}
	return "delta", remote.Revision - local.Revision, target.ChildBytes
}
func allowed(a string) bool {
	return a == "full" || a == "v1-only" || a == "delta" || a == "up-to-date" || a == "adopt"
}
func pack(v any) []byte { b, _ := json.Marshal(v); return b }
func (d delivery) validate(self distnet.Peer, prefix netip.Prefix) error {
	bad := errors.New("会话清单、块摘要或中继名单无效")
	if d.Version != 1 || len(d.Roster) == 0 || len(d.Roster) > 128 || (d.Topology != "chain" && d.Topology != "p2p") {
		return bad
	}
	if err := d.Chunks.Validate(); err != nil {
		return err
	}
	if (d.Image.V1 == nil) != (len(d.Chunks.Sections) == 1) {
		return bad
	}
	for i, section := range d.Chunks.Sections {
		m := d.Image.V0
		if i == 1 {
			m = *d.Image.V1
		}
		if string(section.Name) != string(m.Slot) || section.Size != m.Size || section.Digest.String() != m.SHA256 {
			return bad
		}
	}
	if d.Image.V1 != nil {
		if d.Image.Release == nil || d.Image.Release.Validate() != nil {
			return bad
		}
		head, _ := d.Image.Release.Latest()
		if d.Image.Release.MatchImage(d.Image.SystemID, d.Image.V1.SHA256) != nil || head.V0Digest != d.Image.BaseIdentity() {
			return bad
		}
	}
	seen := map[string]bool{}
	for _, p := range d.Roster {
		addr, e := netip.ParseAddrPort(p.Address)
		if e != nil || !prefix.Contains(addr.Addr()) || addr.Port() == 0 || seen[p.Pin] || len(p.Pin) != 64 {
			return bad
		}
		seen[p.Pin] = true
		if p.Pin == self.Pin && p != self {
			return bad
		}
	}
	if !seen[self.Pin] {
		return bad
	}
	return nil
}
