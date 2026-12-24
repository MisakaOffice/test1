package cloudfleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"

	"clouddesktop/shared/autojoin"
)

const joinMAC = "02:11:22:33:44:55"
const joinURL = "https://192.168.1.12:9845"

var joinPin = strings.Repeat("a", 64)
var joinTicket = strings.Repeat("b", 64)

func TestAutoJoinOptIn(test *testing.T) {
	cfg, err := parseConfig([]byte(`{"auto_join":true}`))
	if err != nil || cfg.AllowPower || cfg.AllowBoot || cfg.AllowLAN || cfg.ServerURL != "" || cfg.EnrollmentToken != "" {
		test.Fatal("automatic approval mode missing or grants control", err)
	}
	for _, input := range []string{`{}`, `{"auto_join":false}`, `{"auto_join":true,"server_url":"https://host"}`, `{"auto_join":true,"enrollment_token":"secret"}`, `{"auto_join":true,"mac":"ff:ff:ff:ff:ff:ff"}`, `{"auto_join":true,"manager_pin":"bad"}`, `{"auto_join":true,"join_ticket":"` + joinTicket + `"}`, `{"auto_join":true,"manager_pin":"` + joinPin + `","join_ticket":"` + joinTicket + `"}`, strings.Replace(configJSON, `{`, `{"manager_pin":"`+joinPin+`",`, 1)} {
		if _, err := parseConfig([]byte(input)); err == nil || strings.Contains(err.Error(), joinTicket) {
			test.Fatal("unsafe automatic enrollment configuration accepted or leaked")
		}
	}
}

func joinAgent(test *testing.T, pxe bool) *service {
	test.Helper()
	agent := testService(test)
	data := `{"auto_join":true}`
	if pxe {
		data = `{"auto_join":true,"manager_pin":"` + joinPin + `","join_ticket":"` + joinTicket + `","mac":"` + joinMAC + `"}`
	}
	cfg, err := parseConfig([]byte(data))
	if err != nil {
		test.Fatal(err)
	}
	cfg.Name, cfg.MAC = "lab", joinMAC
	agent.cfg = cfg
	agent.client = nil
	return agent
}

func TestAutoJoinDurableApprovalAndRestart(test *testing.T) {
	for _, pxe := range []bool{false, true} {
		agent := joinAgent(test, pxe)
		var saved []byte
		persist := func(next credentials) error {
			var err error
			saved, err = json.Marshal(next)
			return err
		}
		agent.persist = persist
		var initial autojoin.Request
		agent.join = func(ctx context.Context, req autojoin.Request, pin string) (autojoin.Binding, error) {
			if len(req.Secret) != 64 || !strings.Contains(string(saved), req.Secret) || req.MAC != joinMAC || req.Name != "lab" || req.InstanceID != "cloudos" || req.OS != "cloudos" || pin != agent.cfg.ManagerPin || req.Ticket != agent.cfg.JoinTicket || strings.Contains(string(saved), joinTicket) {
				test.Fatal("identity was sent before durable claim or wrong enrollment request")
			}
			initial = req
			return autojoin.Binding{}, fmt.Errorf("%w: %s", autojoin.ErrPending, req.Secret)
		}
		if err := agent.tick(test.Context()); !errors.Is(err, autojoin.ErrPending) || strings.Contains(err.Error(), initial.Secret) {
			test.Fatal("pending approval not handled privately")
		}
		if _, err := parseState(saved, agent.cfg, "clone"); err == nil {
			test.Fatal("pending identity migrated to another machine")
		}
		agent = joinAgent(test, pxe)
		agent.cfg.Name = "new-hostname-after-reboot"
		var err error
		agent.state, err = parseState(saved, agent.cfg, agent.machineID)
		if err != nil {
			test.Fatal(err)
		}
		agent.persist = persist
		agent.join = func(ctx context.Context, req autojoin.Request, pin string) (autojoin.Binding, error) {
			if req != initial || pin != agent.cfg.ManagerPin {
				test.Fatal("retry changed approval identity")
			}
			return autojoin.Binding{URL: joinURL, Pin: joinPin, Token: "issued", TerminalID: 15}, nil
		}
		if err := agent.connect(test.Context()); err != nil || agent.client == nil || strings.Contains(string(saved), initial.Secret) || strings.Contains(string(saved), joinTicket) {
			test.Fatal("binding not persisted privately", err)
		}
		state, err := parseState(saved, agent.cfg, agent.machineID)
		if err != nil || state.TerminalID != 15 || state.Token != "issued" || state.Pin != joinPin || state.ServerURL != joinURL || state.MAC != joinMAC {
			test.Fatal("incomplete binding", err)
		}
		for _, invalid := range []string{strings.Replace(string(saved), joinMAC, "02:11:22:33:44:77", 1), strings.Replace(string(saved), joinURL, "http://host", 1), strings.Replace(string(saved), joinPin, "", 1)} {
			if _, err := parseState([]byte(invalid), agent.cfg, agent.machineID); err == nil {
				test.Fatal("mismatched state accepted")
			}
		}
	}
}

func TestAutoJoinRefusesBadBindingAndSaveFailure(test *testing.T) {
	agent := joinAgent(test, true)
	agent.persist = func(credentials) error { return errors.New("cannot save") }
	agent.join = func(context.Context, autojoin.Request, string) (autojoin.Binding, error) {
		test.Fatal("contacted manager without durable identity")
		return autojoin.Binding{}, nil
	}
	if agent.connect(test.Context()) == nil {
		test.Fatal("ignored persistence failure")
	}
	agent.persist = func(credentials) error { return nil }
	for _, binding := range []autojoin.Binding{
		{URL: joinURL, Pin: strings.Repeat("c", 64), TerminalID: 3, Token: "private"},
		{URL: "http://host", Pin: joinPin, TerminalID: 3, Token: "private"},
		{URL: "https://host/other", Pin: joinPin, TerminalID: 3, Token: "private"},
		{URL: joinURL, Pin: joinPin, TerminalID: 0, Token: "private"},
	} {
		agent.join = func(context.Context, autojoin.Request, string) (autojoin.Binding, error) { return binding, nil }
		if err := agent.connect(test.Context()); err == nil || agent.state.Token != "" || agent.client != nil || strings.Contains(err.Error(), "private") {
			test.Fatal("accepted or exposed untrusted binding")
		}
	}
	secret := agent.state.JoinSecret
	agent.persist = func(credentials) error { return errors.New("save failed") }
	agent.join = func(context.Context, autojoin.Request, string) (autojoin.Binding, error) {
		return autojoin.Binding{URL: joinURL, Pin: joinPin, TerminalID: 3, Token: "private"}, nil
	}
	if err := agent.connect(test.Context()); err == nil || agent.client != nil || agent.state.Token != "" || agent.state.JoinSecret != secret {
		test.Fatal("lost retry identity on binding save failure")
	}
}

func TestAutoJoinRediscoveryPreservesBinding(test *testing.T) {
	agent := joinAgent(test, false)
	agent.state = credentials{ServerURL: joinURL, MAC: joinMAC, MachineID: agent.machineID, Pin: joinPin, Token: "issued", TerminalID: 15, Last: 31, LastBoot: 7, Pending: []receipt{{31, progress{Status: "scheduled"}}}}
	if err := agent.connect(test.Context()); err != nil || agent.client == nil {
		test.Fatal("cannot restore pinned connection", err)
	}
	const moved = "https://192.168.1.22:9845"
	finds := 0
	agent.find = func(ctx context.Context, pin string) (string, error) {
		finds++
		if pin != joinPin {
			test.Fatal("rediscovery without existing pin")
		}
		return moved, nil
	}
	var saved credentials
	agent.persist = func(state credentials) error { saved = state; return nil }
	agent.client.Transport = fleetTransport(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Authorization") != "Bearer issued" {
			test.Fatal("lost credential")
		}
		if request.URL.Host == "192.168.1.12:9845" {
			return nil, errors.New("private transport error")
		}
		if request.URL.Host != "192.168.1.22:9845" {
			test.Fatal("wrong endpoint")
		}
		return fleetReply(401, "private")
	})
	if err := agent.tick(test.Context()); err == nil || strings.Contains(err.Error(), "private") || saved.ServerURL != moved || saved.Pin != joinPin || saved.Last != 31 || saved.LastBoot != 7 || len(saved.Pending) != 1 || saved.Token != "issued" {
		test.Fatal("failed to retain binding during relocation")
	}
	if err := agent.tick(test.Context()); !errors.Is(err, httpStatus(401)) || finds != 1 || agent.state.Token != "issued" {
		test.Fatal("credential rejection caused fallback or reenrollment")
	}
}

func TestAutoJoinSelectInterface(test *testing.T) {
	makeDevice := func(mac string, flags net.Flags) net.Interface {
		address, _ := net.ParseMAC(mac)
		return net.Interface{HardwareAddr: address, Flags: flags}
	}
	devices := []net.Interface{makeDevice("02:11:22:33:44:00", net.FlagLoopback|net.FlagUp), makeDevice(joinMAC, 0), makeDevice("02:11:22:33:44:66", net.FlagUp)}
	for preferred, want := range map[string]string{"": "02:11:22:33:44:66", joinMAC: joinMAC} {
		device, err := selectInterface(devices, preferred)
		if err != nil || device.HardwareAddr.String() != want {
			test.Fatal("incorrect interface selection")
		}
	}
	if _, err := selectInterface(devices, "02:11:22:33:44:77"); err == nil {
		test.Fatal("changed bound MAC")
	}
}

func TestAutoJoinHostIdentity(test *testing.T) {
	mac, _ := net.ParseMAC(joinMAC)
	second, _ := net.ParseMAC("02:11:22:33:44:66")
	devices := []net.Interface{{Index: 1, HardwareAddr: second, Flags: net.FlagUp}, {Index: 2, HardwareAddr: mac, Flags: net.FlagUp | net.FlagRunning}}
	for _, saved := range []string{"", joinMAC} {
		cfg := config{AutoJoin: true}
		device, err := cfg.resolveHost(devices, saved, "cloudos")
		if err != nil || device.HardwareAddr.String() != joinMAC || cfg.MAC != joinMAC || !validText(cfg.Name, 128) {
			test.Fatal("unstable first boot interface or name", err)
		}
	}
	cfg := config{AutoJoin: true}
	if _, err := cfg.resolveHost(devices[:1], joinMAC, "lab"); err == nil {
		test.Fatal("bound host fell back to a different MAC")
	}
	manual, err := parseConfig([]byte(configJSON))
	if err != nil {
		test.Fatal(err)
	}
	if _, err := manual.resolveHost(devices, "", "other"); err != nil || manual.Name != "教室 01" || manual.MAC != joinMAC {
		test.Fatal("manual configuration changed")
	}
}

func TestAutoJoinIgnoresLiveBootAndSecrets(test *testing.T) {
	const root = "1 0 8:3 / / rw,relatime - ext4 /dev/sda3 rw\n"
	for _, cmdline := range []string{"boot=live", "cloudos.pxe=1", "cloudos.pxe", "fetch=http://example.org/root", "cloudos.join=" + joinTicket} {
		if installed(cmdline, root) {
			test.Fatal("live network boot accepted as installed")
		}
	}
}
