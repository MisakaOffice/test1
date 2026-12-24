package localipc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"clouddesktop/shared/fleet"
)

type testHandler struct {
	settings fleet.Settings
	decision string
	id       int64
}

func (handler *testHandler) Status() fleet.LocalStatus {
	return fleet.LocalStatus{Terminal: fleet.Terminal{ID: 17}, Logs: []string{"ready"}}
}

func (handler *testHandler) Configure(settings fleet.Settings) error {
	handler.settings = settings
	return errors.New("failed to save " + settings.EnrollmentToken)
}

func (handler *testHandler) Respond(id int64, decision string) error {
	handler.id, handler.decision = id, decision
	return nil
}

func TestSettingsRestrictedAndErrorsRedacted(test *testing.T) {
	const input = `{"op":"configure","settings":{"server_url":"https://example.org","enrollment_token":"secret"}}`
	for _, privileged := range []bool{false, true} {
		handler := &testHandler{}
		reply := dispatch(strings.NewReader(input+"\n"), privileged, handler)
		data, err := json.Marshal(reply)
		if err != nil || reply.Error == "" || bytes.Contains(data, []byte("secret")) || (handler.settings.EnrollmentToken == "secret") != privileged {
			test.Fatalf("bad settings boundary: privileged=%v", privileged)
		}
	}
}

func TestRejectInvalidRequests(test *testing.T) {
	for _, input := range []string{
		`{"op":"exec"}`, `{"op":"status","shell":"run"}`, `{"op":"status"}{}`,
		`{"op":"respond","task_id":0,"decision":"accept"}`,
		`{"op":"respond","task_id":1,"decision":"open"}`,
		`{"op":"respond","task_id":1,"decision":"accept","settings":{}}`,
		`{"op":"configure","settings":{},"privileged":true}`,
		`{"op":"status"}` + strings.Repeat(" ", 65536),
	} {
		handler := &testHandler{}
		if reply := dispatch(strings.NewReader(input+"\n"), false, handler); reply.Error == "" || handler.id != 0 {
			test.Fatal("accepted invalid request")
		}
	}
}

func TestStatusAndResponses(test *testing.T) {
	handler := &testHandler{}
	reply := dispatch(strings.NewReader("{\"op\":\"status\"}\n"), false, handler)
	if reply.Status == nil || reply.Status.Terminal.ID != 17 || reply.Error != "" {
		test.Fatal("missing status")
	}
	for _, decision := range []string{"accept", "reject", "end"} {
		input := `{"op":"respond","task_id":9,"decision":"` + decision + `"}`
		if reply := dispatch(strings.NewReader(input+"\n"), false, handler); reply.Error != "" || handler.id != 9 || handler.decision != decision {
			test.Fatalf("did not dispatch %q", decision)
		}
	}
}

func TestClientCancelled(test *testing.T) {
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if _, err := Status(ctx); !errors.Is(err, context.Canceled) {
		test.Fatalf("canceled status: %v", err)
	}
}
