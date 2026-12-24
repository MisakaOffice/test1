package netboot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeploymentRequiresCompletedTransferAndReceipt(t *testing.T) {
	server := newSession(testLink, tinyMedia(t))
	const mac = "02:11:22:33:44:55"
	var received []string
	server.enrollment = Enrollment{Pin: strings.Repeat("a", 64), Complete: func(ctx context.Context, pin, device, digest string) error {
		if pin != server.enrollment.Pin || device != mac {
			t.Fatal("wrong identity")
		}
		received = append(received, digest)
		return nil
	}}
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = "192.168.12.8:4000"
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	if script := request("GET", "/boot.ipxe?mac="+mac, "").Body.String(); strings.Contains(script, "cloudos.join=") {
		t.Fatal("HTTP alone enabled automatic enrollment")
	}
	server.proxyBoot(mac, "")
	script := request("GET", "/boot.ipxe?mac="+mac, "").Body.String()
	arg := func(key string) string {
		for _, field := range strings.Fields(script) {
			if val, ok := strings.CutPrefix(field, key+"="); ok {
				return val
			}
		}
		return ""
	}
	if arg("cloudos.manager") != server.enrollment.Pin || len(arg("cloudos.join")) != 64 {
		t.Fatal("missing per-install enrollment")
	}
	report := "/report/" + arg("cloudos.report")
	if request("POST", report, "installed").Code == 204 || len(received) != 0 {
		t.Fatal("premature receipt accepted")
	}
	request("GET", "/live/filesystem.squashfs", "")
	if request("POST", report, "installed").Code != 204 || len(received) != 1 || received[0] != fmt.Sprintf("%x", sha256.Sum256([]byte(arg("cloudos.join")))) {
		t.Fatal("enrollment not recorded")
	}
	if request("POST", report, "installed").Code == 204 || len(received) != 1 {
		t.Fatal("receipt replayed")
	}
}

func tinyMedia(t *testing.T) *Media {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.iso")
	if err := os.WriteFile(path, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	return &Media{file: file, size: 4, files: map[string]extent{"filesystem.squashfs": {size: 4}}}
}

func TestHTTPBootScopeAndReceipt(t *testing.T) {
	server := newSession(testLink, tinyMedia(t))
	if !strings.HasPrefix(string(testLink.autoexec()), "#!ipxe\ndhcp\nchain http://192.168.12.5:9844/boot.ipxe") {
		t.Fatal("iPXE chain attempted before DHCP")
	}
	request := func(method, path, peer string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.RemoteAddr = peer
		response := httptest.NewRecorder()
		server.ServeHTTP(response, req)
		return response
	}
	peer := "192.168.12.8:4900"
	for _, path := range []string{"/", "/live/../private", "/live/unknown", "/live/boot.ipxe"} {
		if request("GET", path, peer, "").Code != 404 {
			t.Fatal(path)
		}
	}
	if request("GET", "/boot.ipxe", "10.1.1.1:4900", "").Code != 403 {
		t.Fatal("outside network")
	}
	if request("POST", "/live/filesystem.squashfs", peer, "").Code != 405 {
		t.Fatal("write request accepted")
	}
	server.boot("52:54:00:12:34:56", "")
	script := request("GET", "/boot.ipxe?mac=52:54:00:12:34:56", peer, "").Body.String()
	if rows := server.Rows(); len(rows) != 1 || rows[0].MAC != "52:54:00:12:34:56" {
		t.Fatal(rows)
	}
	for _, part := range []string{"#!ipxe", "initrd=initrd.img", "cloudos.pxe=1", "fetch=http://192.168.12.5:9844/live/filesystem.squashfs", "boot=live", "cloudos.report="} {
		if !strings.Contains(script, part) {
			t.Fatal(script)
		}
	}
	token := strings.Fields(strings.Split(script, "cloudos.report=")[1])[0]
	if request("POST", "/report/"+token, "192.168.12.9:4900", "installed").Code == 204 {
		t.Fatal("wrong peer")
	}
	if request("GET", "/live/filesystem.squashfs", peer, "").Body.String() != "data" {
		t.Fatal("bad payload")
	}
	if rows := server.Rows(); len(rows) != 1 || rows[0].Progress != 100 || strings.Contains(rows[0].Stage, "安装完成") {
		t.Fatal(rows)
	}
	if request("POST", "/report/"+token, peer, "installed").Code != 204 || server.Rows()[0].Stage != "安装完成（终端回报）" {
		t.Fatal(server.Rows())
	}
}

func TestInterfaceControlLoopback(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = enableInfo(conn); err != nil {
		t.Fatal(err)
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}
		link := Link{Index: iface.Index, Prefix: netip.MustParsePrefix("127.0.0.1/8")}
		conn.SetDeadline(time.Now().Add(time.Second))
		if _, _, err = conn.WriteMsgUDP([]byte("check"), link.outputControl(), conn.LocalAddr().(*net.UDPAddr)); err != nil {
			t.Fatal(err)
		}
		var packet, control [128]byte
		_, length, _, _, err := conn.ReadMsgUDP(packet[:], control[:])
		if err != nil || packetInterface(control[:length]) != iface.Index {
			t.Fatalf("%v %x", err, control[:length])
		}
		return
	}
	t.Fatal("no loopback")
}

func TestLocalLifecycle(t *testing.T) {
	link := Link{Prefix: netip.MustParsePrefix("127.0.0.2/8")}
	server := newSession(link, tinyMedia(t))
	if err := server.listen(t.Context(), map[string][]byte{"ipxe.efi": []byte("test")}, ports{}); err != nil {
		t.Fatal(err)
	}
	defer server.Stop()
	address := server.listener.Addr().String()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	reply, err := client.Get("http://" + address + "/live/filesystem.squashfs")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reply.Body)
	reply.Body.Close()
	if err != nil || !bytes.Equal(data, []byte("data")) {
		t.Fatal(err, string(data))
	}
	server.Stop()
	server.Stop()
	if _, err := client.Get("http://" + address); err == nil {
		t.Fatal("still listening")
	}
	if _, err := Start(context.Background(), link, "invalid.iso"); err == nil {
		t.Fatal("allow loopback in production")
	}
}

func TestBusyHTTPPortRollsBackUDP(t *testing.T) {
	link := Link{Prefix: netip.MustParsePrefix("127.0.0.1/8")}
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	addr := udp.LocalAddr().(*net.UDPAddr)
	udp.Close()
	server := newSession(link, tinyMedia(t))
	if err = server.listen(t.Context(), nil, ports{tftp: uint16(addr.Port), http: uint16(busy.Addr().(*net.TCPAddr).Port)}); err == nil {
		server.Stop()
		t.Fatal("started when HTTP port was busy")
	}
	reused, err := net.ListenUDP("udp4", addr)
	if err != nil {
		t.Fatal("TFTP listener leaked", err)
	}
	reused.Close()
}
