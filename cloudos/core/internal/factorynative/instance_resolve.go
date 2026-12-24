package factorynative

import (
	"context"
	"errors"
	"maps"
	"os"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func instanceVersionSources(row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) ([]versionSource, versionSource, error) {
	layers := []versionSource{{Name: baseName}}
	roles := []systemcatalog.Role{systemcatalog.RoleV0}
	if row.DefaultSlot == "V1" {
		layers = append(layers, versionSource{Name: imagebundle.V1Filename})
		roles = append(roles, systemcatalog.RoleV1)
	}
	layers = append(layers, versionSource{Name: activeName})
	for index, role := range append(roles, systemcatalog.RoleActive) {
		file := files[role]
		if file == nil {
			return nil, versionSource{}, systemcatalog.ErrOwnership
		}
		info, err := file.Stat()
		if err != nil {
			return nil, versionSource{}, err
		}
		layers[index].Source = chainSource{Reader: file, Size: info.Size()}
	}
	return layers[:len(roles)], layers[len(roles)], nil
}

func resolveWindowsMode(ctx context.Context, catalog systemcatalog.Catalog, request systemcatalog.WindowsResolution, verify windowsDeploymentCheck, space func(uint64) error, clean func(*diskImage) error) (systemcatalog.Instance, error) {
	if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
		return systemcatalog.Instance{}, errors.Join(systemcatalog.ErrBusy, err)
	}
	return catalog.ResolveWindows(ctx, request, func(pool string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File, stage *os.Root) error {
		entry, err := verify(pool, row, files)
		if err != nil {
			return err
		}
		if !windowsBootEntry.MatchString(entry) {
			return errInstanceBootEntryMissing
		}
		layers, leaf, err := instanceVersionSources(row, files)
		if err != nil {
			return err
		}
		selected := layers[len(layers)-1]
		parent, err := readEnvelope(selected.Source.Reader, selected.Source.Size)
		if err != nil {
			return err
		}
		proposed := maps.Clone(files)
		slot, parentName := row.DefaultSlot, selected.Name
		if request.Action == "save" {
			parent, err = composeVersion(ctx, stage, imagebundle.V1Filename, layers, leaf, space)
			if err != nil {
				return err
			}
			slot, parentName = "V1", imagebundle.V1Filename
			version, err := stage.Open(parentName)
			if err != nil {
				return err
			}
			defer version.Close()
			proposed[systemcatalog.RoleV1] = version
			stat, err := version.Stat()
			if err != nil {
				return err
			}
			_, image, _, err := compositionChain(ctx, layers[:1], versionSource{Name: parentName, Source: chainSource{Reader: version, Size: stat.Size()}})
			if err != nil {
				return err
			}
			if err := clean(image); err != nil {
				return err
			}
		} else if err := space(0); err != nil {
			return err
		}
		return stageVersionComposition(ctx, stage, activeName, func(file *os.File) error {
			if err := writeBlankInstanceLeaf(ctx, file, parent, parentName); err != nil {
				return err
			}
			proposed[systemcatalog.RoleActive] = file
			if err := verifyInstanceBootChain(slot, proposed); err != nil {
				return err
			}
			return requireEmptyWindowsLeaf(file)
		})
	})
}
