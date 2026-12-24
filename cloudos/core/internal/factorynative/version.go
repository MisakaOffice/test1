package factorynative

const VersionReceiptSchema = 4

type VersionResult struct {
	LineageID           string          `json:"lineageId,omitempty"`
	V0SHA256            string          `json:"v0Sha256,omitempty"`
	ContentSHA256       string          `json:"contentSha256,omitempty"`
	SchemaVersion       int             `json:"schemaVersion"`
	SystemID            string          `json:"systemId"`
	Action              string          `json:"action"`
	Version             string          `json:"version"`
	Draft               bool            `json:"draft"`
	Persistent          bool            `json:"persistent,omitempty"`
	Previous            string          `json:"previous"`
	PublishedGeneration uint64          `json:"publishedGeneration"`
	PublishedRevision   uint64          `json:"publishedRevision,omitempty"`
	PublishedReleaseID  string          `json:"publishedReleaseId,omitempty"`
	BootSlot            string          `json:"bootSlot,omitempty"`
	BootNext            string          `json:"bootNext,omitempty"`
	Verification        string          `json:"verification"`
	MaintenanceWarning  string          `json:"maintenanceWarning,omitempty"`
	ReclaimedFiles      []string        `json:"reclaimedFiles,omitempty"`
	ReclaimedBytes      uint64          `json:"reclaimedBytes,omitempty"`
	SkippedFiles        []string        `json:"skippedFiles,omitempty"`
	CompactedBytes      uint64          `json:"compactedBytes,omitempty"`
	Storage             *StorageSummary `json:"storage,omitempty"`
	StorageWarning      string          `json:"storageWarning,omitempty"`
}

type StorageSummary struct {
	CacheTotalBytes          uint64 `json:"cacheTotalBytes"`
	CacheFreeBytes           uint64 `json:"cacheFreeBytes"`
	BaseBytes                uint64 `json:"baseBytes"`
	ActiveBytes              uint64 `json:"activeBytes"`
	PublishedBytes           uint64 `json:"publishedBytes"`
	ReclaimableBytes         uint64 `json:"reclaimableBytes"`
	OrphanBytes              uint64 `json:"orphanBytes"`
	BaseDynamic              bool   `json:"baseDynamic"`
	BaseVirtualBytes         uint64 `json:"baseVirtualBytes"`
	BaseCompactEstimateBytes uint64 `json:"baseCompactEstimateBytes,omitempty"`
}

func ValidVersionVerb(verb string) bool {
	switch verb {
	case "baseline-status", "baseline-boot-status", "baseline-start", "baseline-update", "baseline-resume",
		"baseline-persist", "baseline-persist-resume", "baseline-persist-publish", "baseline-persist-discard",
		"baseline-publish", "baseline-discard", "baseline-rollback", "baseline-init",
		"baseline-migrate", "baseline-migrate-rollback", "baseline-recover", "baseline-reclaim",
		"baseline-reclaim-orphans", "baseline-repair", "baseline-compact-base", "baseline-compact-base-rollback":
		return true
	default:
		return false
	}
}
