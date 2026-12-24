package vhdx

import metadata "clouddesktop/shared/vhdx"

type GUID = metadata.GUID
type Info = metadata.Info
type ParentLocator = metadata.ParentLocator

const (
	KiB                          = metadata.KiB
	MiB                          = metadata.MiB
	DefaultDynamicBlockSize      = metadata.DefaultDynamicBlockSize
	DefaultDifferencingBlockSize = metadata.DefaultDifferencingBlockSize
	PayloadBlockNotPresent       = metadata.PayloadBlockNotPresent
	PayloadBlockUndefined        = metadata.PayloadBlockUndefined
	PayloadBlockZero             = metadata.PayloadBlockZero
	PayloadBlockUnmapped         = metadata.PayloadBlockUnmapped
	PayloadBlockFullyPresent     = metadata.PayloadBlockFullyPresent
	PayloadBlockPartiallyPresent = metadata.PayloadBlockPartiallyPresent
	SectorBitmapBlockNotPresent  = metadata.SectorBitmapBlockNotPresent
	SectorBitmapBlockPresent     = metadata.SectorBitmapBlockPresent
	ParentKeyLinkage             = metadata.ParentKeyLinkage
	ParentKeyLinkage2            = metadata.ParentKeyLinkage2
	ParentKeyRelativePath        = metadata.ParentKeyRelativePath
	ParentKeyVolumePath          = metadata.ParentKeyVolumePath
	ParentKeyAbsoluteWin32Path   = metadata.ParentKeyAbsoluteWin32Path
)

var ParentLocatorTypeVHDX = metadata.ParentLocatorTypeVHDX

func Inspect(path string) (*Info, error)  { return metadata.Inspect(path) }
func NewGUID() (GUID, error)              { return metadata.NewGUID() }
func ParseGUID(text string) (GUID, error) { return metadata.ParseGUID(text) }
