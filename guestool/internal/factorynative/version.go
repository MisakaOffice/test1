package factorynative

const VersionReceiptSchema = 4

type VersionResult struct {
	SchemaVersion       int    `json:"schemaVersion"`
	SystemID            string `json:"systemId"`
	Action              string `json:"action"`
	Version             string `json:"version"`
	Draft               bool   `json:"draft"`
	Previous            string `json:"previous"`
	PublishedGeneration uint64 `json:"publishedGeneration"`
	PublishedRevision   uint64 `json:"publishedRevision,omitempty"`
	PublishedReleaseID  string `json:"publishedReleaseId,omitempty"`
	BootSlot            string `json:"bootSlot,omitempty"`
	BootNext            string `json:"bootNext,omitempty"`
	Verification        string `json:"verification"`
	MaintenanceWarning  string `json:"maintenanceWarning,omitempty"`
}

func ValidVersionVerb(verb string) bool {
	switch verb {
	case "baseline-status", "baseline-start", "baseline-update", "baseline-resume",
		"baseline-publish", "baseline-discard", "baseline-rollback", "baseline-init",
		"baseline-migrate", "baseline-migrate-rollback", "baseline-recover", "baseline-reclaim":
		return true
	default:
		return false
	}
}
