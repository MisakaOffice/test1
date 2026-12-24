package cachelayout

const (
	Systems       = "CloudOS/Systems"
	UserData      = "CloudOS/UserData"
	Transfer      = "CloudOS/Transfer"
	Control       = "CloudOS/Control"
	Temp          = "CloudOS/Temp"
	WindowsPrefix = "Windows-"
	LinuxPrefix   = "Linux-"
	FactoryDir    = WindowsPrefix + "factory"
	Factory       = Systems + "/" + FactoryDir
	FactoryActive = `\CloudOS\Systems\` + FactoryDir + `\active.vhdx`
)

func ValidID(id string) bool {
	if len(id) != 32 || id == "00000000000000000000000000000000" {
		return false
	}
	for _, digit := range id {
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	return true
}

func LinuxDir(id string) string   { return LinuxPrefix + id }
func WindowsDir(id string) string { return WindowsPrefix + id }
