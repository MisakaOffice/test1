package fastboot

import (
	"math"
	"testing"
)

func TestCheckSpace(t *testing.T) {
	const (
		mib    = 1 << 20
		gib    = 1 << 30
		floors = 16*gib + 64*mib
	)
	disk := DiskSpace{Virtual: 32 * gib}
	for _, test := range []struct {
		name  string
		input SpaceInput
		want  SpaceReport
	}{
		{
			name:  "V2 single disk",
			input: SpaceInput{Free: 62 * gib, Disks: []DiskSpace{disk}},
			want:  SpaceReport{Required: 48*gib + 576*mib},
		},
		{
			name:  "V2 simultaneous disks",
			input: SpaceInput{Free: 62 * gib, Disks: []DiskSpace{disk, disk}},
			want:  SpaceReport{Required: 81*gib + 64*mib, Shortfall: 19*gib + 64*mib},
		},
		{
			name: "exact fit rounds overhead per disk",
			input: SpaceInput{
				Free: floors + 68, PageGrowth: 1, Safety: 2, Temporary: 3,
				Disks: []DiskSpace{{Virtual: 65, Reusable: 1}, {Virtual: 1}},
			},
			want: SpaceReport{Required: floors + 68},
		},
		{
			name: "excess reuse cannot offset another disk",
			input: SpaceInput{
				Free:  floors + 64,
				Disks: []DiskSpace{{Virtual: 1, Reusable: 3}, {Virtual: 64}},
			},
			want: SpaceReport{Required: floors + 65, Shortfall: 1},
		},
		{
			name: "growth above both floors with no free space",
			input: SpaceInput{
				PageGrowth: 15 * gib, Safety: gib + 1, Temporary: 64*mib + 2, OtherGrowth: 3,
				Disks: []DiskSpace{{Virtual: 64, Reusable: 65}},
			},
			want: SpaceReport{Required: floors + 6, Shortfall: floors + 6},
		},
		{
			name: "maximum representable requirement",
			input: SpaceInput{
				Free: math.MaxUint64, OtherGrowth: math.MaxUint64 - floors - 2,
				Disks: []DiskSpace{{Virtual: 1}},
			},
			want: SpaceReport{Required: math.MaxUint64},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := CheckSpace(test.input)
			if got != test.want || (err != nil) != (test.want.Shortfall > 0) {
				t.Fatalf("CheckSpace() = %+v, %v; want %+v, error iff short", got, err, test.want)
			}
		})
	}
}

func TestCheckSpaceRejectsInvalidBudget(t *testing.T) {
	disks := []DiskSpace{{Virtual: 1}}
	for _, test := range []struct {
		name  string
		input SpaceInput
	}{
		{"missing disks", SpaceInput{}},
		{"zero virtual capacity", SpaceInput{Disks: []DiskSpace{{Virtual: 64}, {}}}},
		{"page growth plus safety", SpaceInput{Disks: disks, PageGrowth: math.MaxUint64, Safety: 1}},
		{"reserve plus temporary", SpaceInput{Disks: disks, Temporary: math.MaxUint64}},
		{"other growth", SpaceInput{Disks: disks, OtherGrowth: math.MaxUint64}},
		{"disk peak before reuse", SpaceInput{Disks: []DiskSpace{{Virtual: math.MaxUint64, Reusable: math.MaxUint64}}}},
		{"combined disks", SpaceInput{Disks: []DiskSpace{{Virtual: 1 << 63}, {Virtual: 1 << 63}}}},
		{"one byte over limit", SpaceInput{Disks: disks, OtherGrowth: math.MaxUint64 - (16 << 30) - (64 << 20) - 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.input.Free = math.MaxUint64
			if got, err := CheckSpace(test.input); err == nil || got != (SpaceReport{}) {
				t.Fatalf("CheckSpace() = %+v, %v; want empty report and error", got, err)
			}
		})
	}
}
