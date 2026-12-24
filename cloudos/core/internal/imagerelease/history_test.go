package imagerelease

import (
	"strings"
	"testing"
)

func TestCompareProvesAncestryAndRejectsForks(t *testing.T) {
	root := historyRoot(t, "a", "b")
	second := appendRelease(t, root, "c")
	third := appendRelease(t, second, "d")
	fork := appendRelease(t, second, "e")
	otherLineage, err := New("win10-ltsc", strings.Repeat("a", 64), strings.Repeat("9", 32), strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	otherBase := historyRoot(t, "f", "b")
	broken := third.Clone()
	broken.Records[1].ParentID = strings.Repeat("1", 64)
	for _, test := range []struct {
		name          string
		local, target History
		want          Comparison
	}{
		{"same", third, third.Clone(), Comparison{Relation: Same}},
		{"behind", root, third, Comparison{Relation: Behind, Distance: 2}},
		{"ahead", third, second, Comparison{Relation: Ahead, Distance: 1}},
		{"fork", third, fork, Comparison{Relation: Conflict}},
		{"other lineage", root, otherLineage, Comparison{Relation: Conflict}},
		{"different base", root, otherBase, Comparison{Relation: DifferentBase}},
		{"old", History{}, third, Comparison{Relation: Unknown}},
		{"broken", root, broken, Comparison{Relation: Unknown}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := Compare(test.local, test.target); got != test.want {
				t.Fatalf("Compare = %+v, want %+v", got, test.want)
			}
		})
	}
	if latest, _ := third.Latest(); latest.Revision != 3 || latest.ParentID != second.Records[1].ID {
		t.Fatalf("invalid head: %+v", latest)
	}
}

func TestHistoryValidatesEveryCanonicalRecord(t *testing.T) {
	root := historyRoot(t, "a", "b")
	again := historyRoot(t, "a", "b")
	if !root.Equal(again) {
		t.Fatal("canonical identity changed")
	}
	second := appendRelease(t, root, "c")
	for _, update := range []func(*Record){
		func(record *Record) { record.ID = strings.Repeat("f", 64) },
		func(record *Record) { record.SystemID = "other" },
		func(record *Record) { record.V0Digest = strings.Repeat("f", 64) },
		func(record *Record) { record.LineageID = strings.Repeat("f", 32) },
		func(record *Record) { record.Revision++ },
		func(record *Record) { record.V1Digest = strings.Repeat("f", 64) },
	} {
		broken := second.Clone()
		update(&broken.Records[1])
		if broken.Validate() == nil {
			t.Fatalf("accepted altered record: %+v", broken.Records[1])
		}
	}
	if (History{Records: second.Records[1:]}).Validate() == nil {
		t.Fatal("accepted missing root")
	}
}

func TestMatchImageIgnoresV0WhileMatchChecksLineage(t *testing.T) {
	root := historyRoot(t, "a", "b")
	base, image := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := root.MatchImage("win10-ltsc", image); err != nil {
		t.Fatal(err)
	}
	if err := root.Match("win10-ltsc", base, image); err != nil {
		t.Fatal(err)
	}
	if root.Match("win10-ltsc", strings.Repeat("c", 64), image) == nil {
		t.Fatal("Match ignored a different V0 lineage")
	}
	if root.MatchImage("win10-ltsc", strings.Repeat("c", 64)) == nil || root.MatchImage("other", image) == nil {
		t.Fatal("MatchImage ignored system or V1 digest")
	}
	if (History{}).MatchImage("win10-ltsc", image) == nil {
		t.Fatal("MatchImage accepted empty history")
	}
}

func historyRoot(t *testing.T, base, image string) History {
	t.Helper()
	history, err := New("win10-ltsc", strings.Repeat(base, 64), strings.Repeat("1", 32), strings.Repeat(image, 64))
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func appendRelease(t *testing.T, history History, image string) History {
	t.Helper()
	next, err := history.Append(strings.Repeat(image, 64))
	if err != nil {
		t.Fatal(err)
	}
	return next
}
