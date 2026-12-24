package main

import (
	"errors"
	"slices"
	"strings"

	"clouddesktop/shared/fleet"
	"github.com/egoist/mygo/ui"
)

type imageEntry struct {
	device fleet.Terminal
	system fleet.System
}

type imagePanel struct {
	query, group string
	source       imageEntry
	selected     map[int64]bool
	selectedOnly bool
	list         ui.ListState
	targets      ui.ListState
}

func (panel *imagePanel) matches(device fleet.Terminal) bool {
	return panel.group == "" || panel.group == "全部分组" || panel.group == groupName(device.Group)
}

func (panel *imagePanel) inventory(devices []fleet.Terminal) []imageEntry {
	query := strings.ToLower(strings.TrimSpace(panel.query))
	var rows []imageEntry
	for _, device := range devices {
		if !panel.matches(device) {
			continue
		}
		if len(device.Systems) == 0 && query == "" {
			rows = append(rows, imageEntry{device: device})
		}
		for _, system := range device.Systems {
			if strings.Contains(strings.ToLower(system.Alias), query) {
				rows = append(rows, imageEntry{device, system})
			}
		}
	}
	return rows
}

func (entry imageEntry) sourceIssue() string {
	device := entry.device
	if entry.system.BlockedReason != "" {
		return entry.system.BlockedReason
	}
	if device.Systems == nil {
		return "尚未取得清单"
	}
	if len(device.Systems) == 0 {
		return "清单中无映像"
	}
	if !device.Online || device.Inventory.OS != "cloudos" || device.InstanceID != "cloudos" {
		return "仅在线 CloudOS 可作为源"
	}
	if !slices.Contains(device.Bindings, cloudBinding) {
		return "CloudOS 未绑定"
	}
	if diff := fleet.CompareImage(entry.system, device); diff.State != "current" || diff.Target.ID != entry.system.ID {
		return diff.Reason
	}
	return ""
}

func (panel *imagePanel) choose(entry imageEntry) bool {
	if entry.device.ID <= 0 || entry.sourceIssue() != "" {
		return false
	}
	panel.source, panel.selected = entry, make(map[int64]bool)
	panel.selectedOnly, panel.targets = false, ui.ListState{}
	return true
}

func (panel *imagePanel) validSource(devices []fleet.Terminal) bool {
	for _, device := range devices {
		if device.ID == panel.source.device.ID {
			return slices.Contains(device.Systems, panel.source.system) && (imageEntry{device, panel.source.system}).sourceIssue() == ""
		}
	}
	return false
}

func sameImageTarget(before, after fleet.Terminal) bool {
	return before.ID == after.ID && before.Group == after.Group && before.Online == after.Online &&
		before.InstanceID == after.InstanceID && before.Inventory.OS == after.Inventory.OS &&
		(before.Systems == nil) == (after.Systems == nil) && slices.Equal(before.Systems, after.Systems)
}

func (panel *imagePanel) retainTargets(before, after []fleet.Terminal) {
	previous := make(map[int64]fleet.Terminal)
	for _, device := range before {
		if panel.selected[device.ID] {
			previous[device.ID] = device
		}
	}
	clear(panel.selected)
	for _, device := range after {
		if old, ok := previous[device.ID]; ok && panel.matches(device) && sameImageTarget(old, device) {
			panel.selected[device.ID] = true
		}
		if device.ID == panel.source.device.ID {
			panel.source.device = device
		}
	}
}

type imageTarget struct {
	device fleet.Terminal
	diff   fleet.ImageComparison
	check  preflight
}

type imageStats struct {
	selected, offline, ready, inCloud int
	states                            map[string]int
}

type imagePlan struct {
	rows     []imageTarget
	groups   map[string]*imageStats
	ready    []fleet.Terminal
	selected int
}

func (panel *imagePanel) plan(data fleet.Snapshot) imagePlan {
	plan := imagePlan{groups: make(map[string]*imageStats)}
	if !panel.validSource(data.Terminals) {
		return plan
	}
	form := draft{kind: "enter_cloudos", tasks: data.Tasks}
	for _, device := range data.Terminals {
		if device.ID == panel.source.device.ID || !panel.matches(device) {
			continue
		}
		selected := panel.selected[device.ID]
		if panel.selectedOnly && !selected {
			continue
		}
		diff := fleet.CompareImage(panel.source.system, device)
		check := form.check(device)
		if device.Online && diff.State != "incremental" && diff.State != "full" {
			check = preflight{"不准备", diff.Reason}
		}
		plan.rows = append(plan.rows, imageTarget{device, diff, check})
		if !selected {
			continue
		}
		plan.selected++
		group := groupName(device.Group)
		stats := plan.groups[group]
		if stats == nil {
			stats = &imageStats{states: make(map[string]int)}
			plan.groups[group] = stats
		}
		stats.selected++
		stats.states[diff.State]++
		if !device.Online {
			stats.offline++
		} else if device.Inventory.OS == "cloudos" && device.InstanceID == "cloudos" {
			stats.inCloud++
		} else if check.eligible() {
			stats.ready++
			plan.ready = append(plan.ready, device)
		}
	}
	return plan
}

func (app *desktop) prepareImages(plan imagePlan) {
	if len(plan.ready) == 0 || app.busy || app.syncError != "" || app.client == nil {
		return
	}
	app.prepareTargets("enter_cloudos", plan.ready, false)
	app.form.imageSource = app.images.source
}

func (app *desktop) validateImages(form draft) error {
	if form.kind != "enter_cloudos" || form.imageSource.device.ID != app.images.source.device.ID || form.imageSource.system != app.images.source.system {
		return errors.New("映像源已变化，请重新选择")
	}
	plan := app.images.plan(app.data)
	if len(plan.ready) == 0 || len(plan.ready) != len(form.ids) || len(form.terminals) != len(form.ids) {
		return errors.New("同传计划已变化，请重新预检")
	}
	for index, device := range plan.ready {
		previous := form.terminals[index]
		if device.ID != form.ids[index] || !sameImageTarget(previous, device) {
			return errors.New("目标机的实例或映像已变化，请重新预检")
		}
	}
	return nil
}
