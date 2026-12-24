package cachelayout

import "clouddesktop/shared/cachelayout"

const (
	Systems       = cachelayout.Systems
	UserData      = cachelayout.UserData
	Transfer      = cachelayout.Transfer
	Control       = cachelayout.Control
	Temp          = cachelayout.Temp
	WindowsPrefix = cachelayout.WindowsPrefix
	LinuxPrefix   = cachelayout.LinuxPrefix
	FactoryDir    = cachelayout.FactoryDir
	Factory       = cachelayout.Factory
	FactoryActive = cachelayout.FactoryActive
)

func ValidID(id string) bool      { return cachelayout.ValidID(id) }
func LinuxDir(id string) string   { return cachelayout.LinuxDir(id) }
func WindowsDir(id string) string { return cachelayout.WindowsDir(id) }
