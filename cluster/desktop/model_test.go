package main

import (
	"reflect"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

func TestServerLimits(test *testing.T) {
	for _, message := range []string{"one\ntwo", strings.Repeat("字", 342)} {
		if _, err := (draft{kind: "notify", ids: []int64{9}, message: message}).command(); err == nil {
			test.Error("accepted invalid notification")
		}
	}
	if _, err := (draft{kind: "group", terminals: sample(), value: strings.Repeat("a", 129)}).edits(); err == nil {
		test.Error("accepted long group")
	}
	if _, err := (draft{kind: "wake", ids: make([]int64, 513)}).command(); err == nil {
		test.Error("accepted oversized command")
	}
}

func sample() []fleet.Terminal {
	return []fleet.Terminal{
		{ID: 9, Name: "设计机", Group: "研发", Online: true, Inventory: fleet.Inventory{Hostname: "LAB-A", IP: "10.1.2.3", MAC: "AB:45"}},
		{ID: 2, Name: "备用机", Group: "研发"},
		{ID: 4, Name: "前台", Online: true},
	}
}

func TestVisibleTargetsNeverIncludeStaleOrHiddenIDs(test *testing.T) {
	chosen := map[int64]bool{9: true, 2: true, 4: true, 90: true}
	for _, query := range []string{" lab-a ", "设计", "10.1.2", "ab:45"} {
		rows := (filter{query: query, group: "研发", status: "在线"}).match(sample())
		if got := targets(rows, chosen); !reflect.DeepEqual(got, []int64{9}) {
			test.Fatalf("%q: targets %v", query, got)
		}
	}
	rows := (filter{status: "离线"}).match(sample())
	if got := targets(rows, chosen); !reflect.DeepEqual(got, []int64{2}) {
		test.Fatal(got)
	}
	rows = (filter{group: "未分组"}).match(sample())
	if got := targets(rows, chosen); !reflect.DeepEqual(got, []int64{4}) {
		test.Fatal(got)
	}
}

func TestConfirmationFreezesTargetsAndValidatesPayload(test *testing.T) {
	ids := []int64{9, 2}
	for _, kind := range []string{"shutdown", "reboot"} {
		for _, minutes := range []string{"", "0", "1.5", "61", "-1"} {
			if _, err := (draft{ids: ids, kind: kind, minutes: minutes}).command(); err == nil {
				test.Fatalf("accepted %s min", minutes)
			}
		}
		for _, minutes := range []string{"1", "60"} {
			cmd, err := (draft{ids: ids, kind: kind, minutes: minutes}).command()
			if err != nil || cmd.Payload.DelaySeconds != map[string]int{"1": 60, "60": 3600}[minutes] {
				test.Fatal(cmd, err)
			}
		}
	}
	for _, invalid := range []draft{{kind: "wake"}, {ids: ids, kind: "notify", message: "  "}, {ids: ids, kind: "unsupported"}} {
		if _, err := invalid.command(); err == nil {
			test.Fatalf("accepted %+v", invalid)
		}
	}
	for _, kind := range []string{"assist", "wake", "cancel_shutdown", "notify"} {
		cmd, err := (draft{ids: ids, kind: kind, message: " 提醒 ", minutes: "60"}).command()
		ids[0] = 5
		if err != nil || cmd.Type != kind || cmd.IDs[0] != 9 || cmd.Payload.DelaySeconds != 0 || kind == "notify" && cmd.Payload.Message != "提醒" {
			test.Fatal(cmd, err)
		}
		ids[0] = 9
	}
}

func TestGroupChangePreservesNameAndRenamePreservesGroup(test *testing.T) {
	terminal := sample()[0]
	for _, kind := range []string{"rename", "group", "remove"} {
		form := draft{kind: kind, value: " 新值 ", terminals: []fleet.Terminal{terminal}}
		edits, err := form.edits()
		want := fleet.Edit{ID: 9, Name: "设计机", Group: "研发", Remove: kind == "remove"}
		if kind == "rename" {
			want.Name = "新值"
		}
		if kind == "group" {
			want.Group = "新值"
		}
		if err != nil || !reflect.DeepEqual(edits, []fleet.Edit{want}) {
			test.Fatal(edits, err)
		}
	}
	if _, err := (draft{kind: "rename", terminals: sample(), value: "重复"}).edits(); err == nil {
		test.Fatal("batch rename allowed")
	}
}
