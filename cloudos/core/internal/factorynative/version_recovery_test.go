package factorynative

import (
	"reflect"
	"testing"

	"clouddesktop/cloudos/core/internal/baseline"
)

func TestNativeRecoveryRestoresRegisteredWorkingFiles(t *testing.T) {
	const txID = "0123456789abcdef0123456789abcdef"
	draft := &baseline.Draft{ID: "11111111111111111111111111111111", FileID: "draft"}
	ordinary := &baseline.WorkingLayer{Role: baseline.NormalRole, FileID: "ordinary"}
	persistent := &baseline.WorkingLayer{Role: baseline.PersistentRole, FileID: "work"}
	activeDraft := &baseline.WorkingLayer{Role: baseline.DraftRole, FileID: draft.FileID}
	for _, scenario := range []struct {
		name   string
		action baseline.Action
		active *baseline.WorkingLayer
		draft  *baseline.Draft
		files  map[string]string
		want   []versionRecoveryMove
		reject bool
	}{
		{"new session before switch", baseline.Normal, ordinary, nil, map[string]string{activeName: "ordinary", "stage": "partial"}, nil, false},
		{"start persistent", baseline.StartPersistent, ordinary, nil, map[string]string{activeName: "new", "retired": "ordinary"}, []versionRecoveryMove{{activeName, "stage", "new", true}, {"retired", activeName, "ordinary", false}}, false},
		{"resume persistent", baseline.ResumePersistent, persistent, nil, map[string]string{activeName: "work"}, nil, false},
		{"publish persistent", baseline.PublishPersistent, persistent, nil, map[string]string{"retired": "work"}, []versionRecoveryMove{{"retired", activeName, "work", false}}, false},
		{"discard persistent", baseline.DiscardPersistent, persistent, nil, map[string]string{"retired": "work"}, []versionRecoveryMove{{"retired", activeName, "work", false}}, false},
		{"wrong persistent", baseline.DiscardPersistent, persistent, nil, map[string]string{"retired": "foreign"}, nil, true},
		{"new session after retirement", baseline.Normal, ordinary, nil, map[string]string{"retired": "ordinary", "stage": "new"}, []versionRecoveryMove{{"retired", activeName, "ordinary", false}}, false},
		{"new session after switch", baseline.Normal, ordinary, nil, map[string]string{activeName: "new", "retired": "ordinary"}, []versionRecoveryMove{{activeName, "stage", "new", true}, {"retired", activeName, "ordinary", false}}, false},
		{"new session with parked old draft", baseline.Normal, activeDraft, draft, map[string]string{"draft": "draft", activeName: "new"}, []versionRecoveryMove{{activeName, "stage", "new", true}, {"draft", activeName, "draft", false}}, false},
		{"first update launch", baseline.StartUpdate, nil, nil, map[string]string{activeName: "new"}, []versionRecoveryMove{{activeName, "stage", "new", true}}, false},
		{"resume after switch", baseline.Resume, ordinary, draft, map[string]string{activeName: "draft", "retired": "ordinary"}, []versionRecoveryMove{{activeName, "draft", "draft", false}, {"retired", activeName, "ordinary", false}}, false},
		{"resume active draft", baseline.Resume, activeDraft, draft, map[string]string{activeName: "draft"}, nil, false},
		{"not yet published", baseline.Publish, activeDraft, draft, map[string]string{activeName: "draft"}, nil, false},
		{"publish after retirement", baseline.Publish, activeDraft, draft, map[string]string{"retired": "draft"}, []versionRecoveryMove{{"retired", activeName, "draft", false}}, false},
		{"publish parked draft", baseline.Publish, ordinary, draft, map[string]string{activeName: "ordinary", "draft": "draft"}, nil, false},
		{"discard parked draft", baseline.Discard, ordinary, draft, map[string]string{activeName: "ordinary", "retired": "draft"}, []versionRecoveryMove{{"retired", "draft", "draft", false}}, false},
		{"wrong retired identity", baseline.Normal, ordinary, nil, map[string]string{activeName: "new", "retired": "foreign"}, nil, true},
		{"missing old draft", baseline.Resume, ordinary, draft, map[string]string{"retired": "ordinary"}, nil, true},
		{"ambiguous new child", baseline.Normal, ordinary, nil, map[string]string{activeName: "new", "retired": "ordinary", "stage": "partial"}, nil, true},
		{"not a fresh identity", baseline.Normal, activeDraft, draft, map[string]string{activeName: "base", "draft": "draft"}, nil, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			tx := baseline.Transaction{ID: txID, Plan: baseline.Plan{Action: scenario.action}}
			catalog := baseline.Catalog{Active: scenario.active, Draft: scenario.draft, Pending: &tx,
				Versions: []baseline.Version{{Image: baseline.Artifact{FileID: "base"}}}}
			files := map[string]string{}
			names := map[string]string{"stage": tx.StageName(), "retired": tx.RetiredName()}
			if scenario.draft != nil {
				names["draft"] = scenario.draft.Name()
			}
			resolve := func(name string) string {
				if actual := names[name]; actual != "" {
					return actual
				}
				return name
			}
			for name, id := range scenario.files {
				files[resolve(name)] = id
			}
			for index := range scenario.want {
				scenario.want[index].from = resolve(scenario.want[index].from)
				scenario.want[index].to = resolve(scenario.want[index].to)
			}
			moves, err := planVersionRecovery(catalog, files)
			if (err != nil) != scenario.reject || !reflect.DeepEqual(moves, scenario.want) {
				t.Fatalf("moves=%+v, error=%v, want %+v", moves, err, scenario.want)
			}
		})
	}
}
