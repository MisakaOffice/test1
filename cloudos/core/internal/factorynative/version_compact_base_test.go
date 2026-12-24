package factorynative

import (
	"errors"
	"testing"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestPlanCompactRecoveryDecidesFromObservedFiles(t *testing.T) {
	fixed, sparse := [32]byte{1}, [32]byte{2}
	tx := baseline.Transaction{ID: "t1", Plan: baseline.Plan{Action: baseline.CompactBase, BaseDigest: fixed, ImageDigest: sparse}}
	retired := tx.RetiredName()
	stage := tx.StageName()
	digests := func(m map[string][32]byte) func(string) ([32]byte, error) {
		return func(name string) ([32]byte, error) {
			if digest, ok := m[name]; ok {
				return digest, nil
			}
			return [32]byte{}, errors.New("unexpected digest of " + name)
		}
	}
	tests := []struct {
		name    string
		tx      baseline.Transaction
		retired string
		present map[string]bool
		digest  map[string][32]byte
		want    compactRecoveryPlan
		unsafe  bool
	}{
		{"never replaced", tx, retired, map[string]bool{baseName: true, stage: true}, map[string][32]byte{baseName: fixed}, compactRecoveryPlan{removeStage: true}, false},
		{"already replaced", tx, retired, map[string]bool{baseName: true, retired: true}, map[string][32]byte{baseName: sparse}, compactRecoveryPlan{resume: true}, false},
		{"mid rename", tx, retired, map[string]bool{stage: true, retired: true}, map[string][32]byte{stage: sparse}, compactRecoveryPlan{resume: true, renameFrom: stage}, false},
		{"replaced but stage lingers", tx, retired, map[string]bool{baseName: true, retired: true, stage: true}, map[string][32]byte{baseName: sparse}, compactRecoveryPlan{}, true},
		{"foreign base", tx, retired, map[string]bool{baseName: true}, map[string][32]byte{baseName: {9}}, compactRecoveryPlan{}, true},
		{"nothing left", tx, retired, map[string]bool{}, nil, compactRecoveryPlan{}, true},
	}
	for _, test := range tests {
		got, err := planCompactRecovery(test.tx, test.retired, test.present, digests(test.digest))
		if test.unsafe {
			if err == nil {
				t.Fatalf("%s: expected an unsafe-state error, got %+v", test.name, got)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Fatalf("%s: got %+v err=%v want %+v", test.name, got, err, test.want)
		}
	}
	rollback := baseline.Transaction{ID: "t2", Plan: baseline.Plan{Action: baseline.RollbackCompactBase, BaseDigest: sparse, ImageDigest: fixed}}
	got, err := planCompactRecovery(rollback, retired, map[string]bool{baseName: true, retired: true}, digests(map[string][32]byte{baseName: sparse}))
	if err != nil || got != (compactRecoveryPlan{}) {
		t.Fatalf("rollback not started: got %+v err=%v", got, err)
	}
	got, err = planCompactRecovery(rollback, retired, map[string]bool{retired: true, rollback.StageName(): true}, digests(map[string][32]byte{retired: fixed}))
	if err != nil || got != (compactRecoveryPlan{resume: true, renameFrom: retired, removeStage: true}) {
		t.Fatalf("rollback mid rename: got %+v err=%v", got, err)
	}
	if _, err := planCompactRecovery(baseline.Transaction{ID: "t3", Plan: baseline.Plan{Action: baseline.Publish}}, retired, nil, nil); !errors.Is(err, baseline.ErrPending) {
		t.Fatalf("non-compact action: err=%v", err)
	}
}

func TestCompactEstimateAndIdentity(t *testing.T) {
	old := &vhdx.Info{VirtualDiskSize: 64 << 20, BlockSize: 2 << 20, LogicalSectorSize: 512, PhysicalSectorSize: 4096,
		LeaveBlocksAllocated: true, FileSize: 64<<20 + 4<<20, VirtualDiskID: vhdx.GUID{1}, DataWriteGUID: vhdx.GUID{2}, FileWriteGUID: vhdx.GUID{3}}
	if got := compactEstimate(old, 4); got == 0 || got > uint64(old.FileSize) {
		t.Fatalf("estimate for 4 kept blocks = %d", got)
	}
	if got := compactEstimate(old, 32); got != 0 {
		t.Fatalf("a full dynamic copy must not report savings, got %d", got)
	}
	dynamic := *old
	dynamic.LeaveBlocksAllocated = false
	if got := compactEstimate(&dynamic, 0); got != 0 {
		t.Fatalf("dynamic base must report no savings, got %d", got)
	}
	next := *old
	next.LeaveBlocksAllocated = false
	next.FileWriteGUID = vhdx.GUID{4}
	if err := checkCompactIdentity(old, &next); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*vhdx.Info){
		"same file guid":  func(info *vhdx.Info) { info.FileWriteGUID = old.FileWriteGUID },
		"other data guid": func(info *vhdx.Info) { info.DataWriteGUID = vhdx.GUID{9} },
		"other size":      func(info *vhdx.Info) { info.VirtualDiskSize += 1 << 20 },
		"still fixed":     func(info *vhdx.Info) { info.LeaveBlocksAllocated = true },
	} {
		bad := next
		mutate(&bad)
		if err := checkCompactIdentity(old, &bad); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
