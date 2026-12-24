package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/desktop"
)

func TestDispatchRequestErrors(t *testing.T) {
	for _, test := range []struct {
		args    []string
		input   string
		status  int
		message string
	}{
		{[]string{"desktop-lan"}, "", 2, "同传命令需要一个操作名"},
		{[]string{"desktop-lan", "status"}, `{"unexpected":1}`, 1, "同传命令或参数无效"},
		{[]string{"maintenance"}, "", 2, "需要一个维护操作名"},
		{[]string{"maintenance", "status"}, `[]`, 1, "无效维护请求"},
		{[]string{"maintenance", "status"}, strings.Repeat(" ", 8193), 1, "维护请求超长"},
		{[]string{"desktop-other"}, "", 2, `unknown command "desktop-other"`},
	} {
		t.Run(strings.Join(test.args, "-"), func(t *testing.T) {
			checkDispatchError(t, test.args, test.input, test.status, test.message)
		})
	}
	for _, suffix := range []string{"status", "mode", "create", "rollback", "start", "image",
		"portable-devices", "portable-list", "portable-export", "portable-preview", "portable-import", "portable-status", "portable-cancel"} {
		t.Run(suffix, func(t *testing.T) {
			checkDispatchError(t, []string{"desktop-" + suffix}, "", 2, "invalid native desktop arguments")
		})
	}
}

func checkDispatchError(t *testing.T, args []string, input string, status int, message string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := dispatch(args, strings.NewReader(input), &stdout, &stderr, nil)
	var reply responseEnvelope
	if code != status || json.Unmarshal(stdout.Bytes(), &reply) != nil || reply.Protocol != 1 || reply.OK ||
		reply.Command != args[0] || reply.Result != nil || reply.Error == nil || reply.Error.Code != "invalid-request" ||
		reply.Error.Message != message || stderr.Len() != 0 {
		t.Fatalf("exit %d stdout=%q stderr=%q", code, &stdout, &stderr)
	}
}

func TestDispatchDesktopReplyAndProgress(t *testing.T) {
	installed := func(_ context.Context, system string, request desktop.Request, progress desktop.Progress) (desktop.Reply, error) {
		if system != "lab" || request.Action != "desktop-start" || progress == nil {
			t.Fatalf("unexpected request %s %+v", system, request)
		}
		progress("boot", 0, 1)
		return desktop.Reply{SystemID: system}, nil
	}
	var stdout, stderr bytes.Buffer
	code := dispatch([]string{"desktop-start", "--system-id", "lab"}, nil, &stdout, &stderr, installed)
	var reply struct {
		Protocol int
		OK       bool
		Command  string
		Result   desktop.Reply
	}
	if code != 0 || json.Unmarshal(stdout.Bytes(), &reply) != nil || reply.Protocol != 1 || !reply.OK ||
		reply.Command != "desktop-start" || reply.Result.SystemID != "lab" ||
		stderr.String() != `{"event":"restore-progress","phase":"boot","done":0,"total":1}`+"\n" {
		t.Fatalf("exit %d stdout=%q stderr=%q", code, &stdout, &stderr)
	}
}
