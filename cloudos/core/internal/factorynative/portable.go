package factorynative

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/imagebundle"
)

type PortablePreview struct {
	SystemID    string   `json:"systemId"`
	Slots       []string `json:"slots"`
	DefaultSlot string   `json:"defaultSlot"`
	SizeBytes   int64    `json:"sizeBytes"`
	CanInstall  bool     `json:"canInstall"`
	Reason      string   `json:"reason,omitempty"`
	Token       string   `json:"token"`
}

type PortableFill func(io.Writer, io.Writer) error

func bindPortablePreview(catalog baseline.Catalog, manifest imagebundle.Manifest, selection string) string {
	data, _ := json.Marshal([]any{"portable-preview-v1", catalog.Binding, catalog.Revision, catalog.Published, catalog.Latest, manifest, selection})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
