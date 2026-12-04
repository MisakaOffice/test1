package factorynative

import (
	"path"
	"strings"

	"clouddesktop/guestool/internal/vhdx"
)

func versionRefersTo(child *vhdx.Info, name string, parent *vhdx.Info) bool {
	if !child.HasParent || child.Parent == nil {
		return false
	}
	if guid, err := child.Parent.Linkage(); parent != nil && err == nil && guid == parent.DataWriteGUID {
		return true
	}
	for key, value := range child.Parent.Entries {
		if key != vhdx.ParentKeyLinkage && strings.EqualFold(strings.TrimRight(path.Base(strings.ReplaceAll(value, `\`, `/`)), " ."), name) {
			return true
		}
	}
	return false
}
