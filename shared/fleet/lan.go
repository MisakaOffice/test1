package fleet

type LANRequest struct {
	SourceID   int64   `json:"source_id"`
	InstanceID string  `json:"instance_id"`
	IDs        []int64 `json:"ids"`
	Digest     string  `json:"digest,omitempty"`
}

type LANPlan struct {
	Digest string   `json:"digest"`
	Batch  string   `json:"batch,omitempty"`
	Source System   `json:"source"`
	Rows   []LANRow `json:"rows"`
}

type LANRow struct {
	ID     int64  `json:"id"`
	Role   string `json:"role"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}
