package systemcatalog

// LinuxInspection describes read-only observations, not a boot authorization.
type LinuxInspection struct {
	Layout string `json:"layout"`
	Assets string `json:"assets"`
	Return string `json:"return"`
}
