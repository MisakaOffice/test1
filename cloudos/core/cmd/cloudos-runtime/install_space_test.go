package main

import (
	"encoding/json"
	"testing"
)

func TestLiveInstallSpaceAllowsLinuxRepositoryWithoutChangingLegacyDefault(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  uint64
	}{{"", 12}, {"12", 12}, {"24", 24}, {"63", 63}, {"0", 0}, {"11", 0}, {"-24", 0}, {"24.5", 0}, {"null", 0}, {`"24"`, 0}} {
		args := map[string]json.RawMessage{}
		if tc.input != "" {
			args["cloudGiB"] = json.RawMessage(tc.input)
		}
		size, err := installSpace(args)
		if (err == nil) != (tc.want != 0) || size != tc.want {
			t.Fatalf("%s: %d, %v", tc.input, size, err)
		}
	}
}
