package factorynative

import (
	"path"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func versionRefersTo(child *vhdx.Info, name string, parent *vhdx.Info) bool {
	if !child.HasParent || child.Parent == nil {
		return false
	}
	if guid, err := child.Parent.Linkage(); parent != nil && err == nil && guid == parent.DataWriteGUID {
		return true
	}
	for key, value := range child.Parent.Entries {
		if key == vhdx.ParentKeyLinkage2 {
			if guid, err := vhdx.ParseGUID(value); parent != nil && err == nil && !guid.IsZero() && guid == parent.DataWriteGUID {
				return true
			}
			continue
		}
		if key != vhdx.ParentKeyLinkage && strings.EqualFold(strings.TrimRight(path.Base(strings.ReplaceAll(value, `\`, `/`)), " ."), name) {
			return true
		}
	}
	return false
}
