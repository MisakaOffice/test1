package manager

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"clouddesktop/shared/autojoin"
)

func joinFixture(t *testing.T) (*server, *Client, *Client) {
	t.Helper()
	dir := t.TempDir()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := &server{db: db, config: cfg, ctx: t.Context(), pin: secret()}
	admin := httptest.NewServer(srv)
	t.Cleanup(admin.Close)
	client, _ := New(admin.URL, cfg.AdminToken)
	viewer, _ := New(admin.URL, cfg.ViewerToken)
	return srv, client, viewer
}

func joinCall(t *testing.T, srv *server, input autojoin.Request, want int) autojoin.Binding {
	t.Helper()
	req := httptest.NewRequest("POST", "https://localhost/api/agent/join", strings.NewReader(marshal(input)))
	req.RemoteAddr = "192.168.1.8:50000"
	output := httptest.NewRecorder()
	srv.joinHTTP(output, req)
	if output.Code != want {
		t.Fatalf("want %d, got %d", want, output.Code)
	}
	var result autojoin.Binding
	if want == 200 && json.Unmarshal(output.Body.Bytes(), &result) != nil {
		t.Fatal("invalid response")
	}
	return result
}

func TestPendingBatchAndRecovery(t *testing.T) {
	srv, client, viewer := joinFixture(t)
	ctx := t.Context()
	first := autojoin.Request{Secret: secret(), Name: "PC-01", MAC: labMAC, OS: "windows"}
	second := autojoin.Request{Secret: secret(), Name: "PC-02", MAC: "02:11:22:33:44:51", OS: "linux", InstanceID: "linux01"}
	for _, input := range []autojoin.Request{first, second, first} {
		joinCall(t, srv, input, 202)
	}
	state, err := client.Snapshot(ctx)
	if err != nil || len(state.Pending) != 2 || len(state.Terminals) != 0 || strings.Contains(marshal(state), first.Secret) {
		t.Fatal("unexpected pending list", err)
	}
	ids := []string{state.Pending[0].ID, state.Pending[1].ID}
	if viewer.Approve(ctx, ids) == nil || client.Approve(ctx, []string{ids[0], secret()}) == nil {
		t.Fatal("accepted invalid batch")
	}
	joinCall(t, srv, first, 202)
	if err := client.Approve(ctx, ids); err != nil {
		t.Fatal(err)
	}
	bound := joinCall(t, srv, first, 200)
	if bound.TerminalID <= 0 || bound.Token == "" || joinCall(t, srv, first, 200) != bound {
		t.Fatal("lost enrollment response not recoverable")
	}
	heartbeat(t, client, bound.Token, "windows", "", "boot1", "", 200)
	other := joinCall(t, srv, second, 200)
	heartbeat(t, client, other.Token, "linux", "linux01", "boot2", "", 200)
	first.Secret = secret()
	joinCall(t, srv, first, 409)
	state, err = client.Snapshot(ctx)
	if err != nil || len(state.Terminals) != 2 || !state.Terminals[0].Online || len(state.Pending) != 0 || strings.Contains(marshal(state), bound.Token) {
		t.Fatal("bad snapshot", err)
	}
}

func TestDeploymentTicketIsSingleUseAndScoped(t *testing.T) {
	srv, client, viewer := joinFixture(t)
	ctx := t.Context()
	input := autojoin.Request{Secret: secret(), Name: "pc", MAC: labMAC, OS: "cloudos", InstanceID: "cloudos", Ticket: secret()}
	if _, err := viewer.DeploymentPin(ctx); err == nil {
		t.Fatal("viewer allowed")
	}
	pin, err := client.DeploymentPin(ctx)
	if err != nil || pin != srv.pin {
		t.Fatal("bad pin", err)
	}
	if err := client.CompleteDeployment(ctx, pin, input.MAC, hash(input.Ticket)); err != nil {
		t.Fatal(err)
	}
	wrong := input
	wrong.MAC = "02:11:22:33:44:51"
	joinCall(t, srv, wrong, 202)
	bound := joinCall(t, srv, input, 200)
	heartbeat(t, client, bound.Token, "cloudos", "cloudos", "boot1", "", 200)
	input.Secret = secret()
	joinCall(t, srv, input, 409)
	guest := autojoin.Request{Secret: secret(), Name: "win", MAC: labMAC, OS: "windows", InstanceID: "win"}
	joinCall(t, srv, guest, 202)
	state, _ := client.Snapshot(ctx)
	for _, item := range state.Pending {
		if item.InstanceID == "win" {
			if err := client.Approve(ctx, []string{item.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if joinCall(t, srv, guest, 200).TerminalID != bound.TerminalID {
		t.Fatal("split device")
	}
	guest.InstanceID = "unknown"
	joinCall(t, srv, guest, 409)
}

func TestLANCertificateAndBoundary(t *testing.T) {
	dir := t.TempDir()
	cert, pin, err := joinCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, again, err := joinCertificate(dir); err != nil || pin != again {
		t.Fatal("identity changed", err)
	}
	srv, _, _ := joinFixture(t)
	endpoint := httptest.NewUnstartedServer(http.HandlerFunc(srv.agentOnly))
	endpoint.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	endpoint.StartTLS()
	defer endpoint.Close()
	client, err := autojoin.Client(pin)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(context.Background(), "GET", endpoint.URL+"/api/manage/snapshot", nil)
	req.Header.Set("Authorization", "Bearer "+srv.config.AdminToken)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("management exposed")
	}
}

func TestGuestRequiresApprovalForUniqueSystemOnExistingDevice(t *testing.T) {
	srv, client, _ := joinFixture(t)
	cloud := enroll(t, client, srv.config.EnrollmentToken, "cloudos", "cloudos", 200)
	heartbeat(t, client, cloud, "cloudos", "cloudos", "boot", "", 200)
	input := autojoin.Request{Secret: secret(), Name: "guest", MAC: labMAC, OS: "windows"}
	joinCall(t, srv, input, 202)
	state, err := client.Snapshot(t.Context())
	if err != nil || len(state.Pending) != 1 || state.Pending[0].InstanceID != "win" {
		t.Fatal("missing explicit candidate", err)
	}
	if err := client.Approve(t.Context(), []string{state.Pending[0].ID}); err != nil {
		t.Fatal(err)
	}
	result := joinCall(t, srv, input, 200)
	if result.InstanceID != "win" || result.TerminalID != 1 || joinCall(t, srv, input, 200) != result {
		t.Fatal("lost instance binding")
	}
	heartbeat(t, client, result.Token, "windows", result.InstanceID, "guest1", "", 200)
	call(t, client, cloud, "POST", "heartbeat", `{"status":"online_cloudos","current_system":"cloudos","instance_id":"cloudos","boot_id":"boot2","systems":[{"os":"linux","id":"one"},{"os":"linux","id":"two"}]}`, 200, nil)
	input.OS = "linux"
	joinCall(t, srv, input, 409)
}

func TestExpiredRequestCannotBeApproved(t *testing.T) {
	srv, client, _ := joinFixture(t)
	input := autojoin.Request{Secret: secret(), Name: "lab", MAC: labMAC, OS: "linux"}
	joinCall(t, srv, input, 202)
	before, _ := client.Snapshot(t.Context())
	if _, err := srv.db.Exec("UPDATE join_queue SET expires=0"); err != nil {
		t.Fatal(err)
	}
	if client.Approve(t.Context(), []string{before.Pending[0].ID}) == nil {
		t.Fatal("expired request accepted")
	}
	joinCall(t, srv, input, 202)
	after, _ := client.Snapshot(t.Context())
	if before.Pending[0].ID == after.Pending[0].ID {
		t.Fatal("expired approval restored")
	}
}
