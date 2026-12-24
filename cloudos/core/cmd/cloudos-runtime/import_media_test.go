package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestHelpListsRemovableMediaCommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"help"}, &stdout, &stderr); code != 0 {
		t.Fatalf("help: %d, %s", code, stdout.String())
	}
	var reply struct {
		Result struct {
			Commands []string `json:"commands"`
		} `json:"result"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"list-import-media", "browse-import-media", "import-media-image"} {
		if !slices.Contains(reply.Result.Commands, name) {
			t.Errorf("help does not advertise %s", name)
		}
	}
}

func TestMediaCommandsRejectInvalidArgumentsBeforeDiskAccess(t *testing.T) {
	for _, args := range [][]string{
		{"list-import-media", "unexpected"},
		{"list-import-media", "--target-disk", "/dev/fake"},
		{"browse-import-media"},
		{"browse-import-media", "--device-id", "/dev/fake"},
		{"browse-import-media", "--device-id", "usb1", "--directory", "../outside"},
		{"import-media-image", "--device-id", "usb1"},
		{"import-media-image", "--device-id", "usb1", "--relative-path", "/tmp/os.qcow2"},
		{"import-media-image", "--device-id", "usb1", "--relative-path", "os.qcow2", "--systems-dir", "/tmp"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		var reply responseEnvelope
		if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if code != 2 || reply.Error == nil || reply.Error.Code != "invalid-request" || strings.Contains(reply.Error.Message, "unknown command") {
			t.Errorf("%v: exit %d, %s", args, code, stdout.String())
		}
	}
}
