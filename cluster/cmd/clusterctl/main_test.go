package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"clouddesktop/cluster/manager"
	"clouddesktop/shared/fleet"
)

func TestLANCommands(t *testing.T) {
	paths := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		var input fleet.LANRequest
		if req.Method != "POST" || json.NewDecoder(req.Body).Decode(&input) != nil || input.SourceID != 7 || input.InstanceID != "main" || len(input.IDs) != 2 || input.IDs[0] != 2 || input.IDs[1] != 3 {
			t.Errorf("bad request: %+v", input)
		}
		paths <- req.URL.Path + input.Digest
		writer.Write([]byte(`{"digest":"reviewed"}`))
	}))
	defer server.Close()
	t.Setenv("CLUSTER_URL", server.URL)
	t.Setenv("CLUSTER_TOKEN", "test")
	var out bytes.Buffer
	args := []string{"lan-plan", "-source", "7", "-instance", "main", "-ids", "2,3"}
	if err := run(t.Context(), args, &out); err != nil || !bytes.Contains(out.Bytes(), []byte("reviewed")) || len(paths) != 1 || <-paths != "/api/manage/lan/plan" {
		t.Fatal(err, out.String())
	}
	args[0] = "lan-prepare"
	for _, extra := range [][]string{{"-confirm"}, {"-digest", "reviewed"}} {
		if run(t.Context(), append(args, extra...), &out) == nil || len(paths) != 0 {
			t.Fatal("missing preview or confirmation")
		}
	}
	if err := run(t.Context(), append(args, "-digest", "reviewed", "-confirm"), &out); err != nil || len(paths) != 1 || <-paths != "/api/manage/lan/preparereviewed" {
		t.Fatal(err)
	}
}

func TestUnifiedCommands(t *testing.T) {
	paths := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		paths <- req.URL.Path
		writer.Write([]byte(`{"code":"single-use"}`))
	}))
	defer server.Close()
	t.Setenv("CLUSTER_URL", server.URL)
	t.Setenv("CLUSTER_TOKEN", "test")
	for _, op := range []string{"pair", "revoke", "boot_system", "enter_cloudos"} {
		var out bytes.Buffer
		args := []string{op, "-ids", "1"}
		path := "dispatch"
		if op == "pair" || op == "revoke" {
			args = append(args, "-instance", "win", "-os", "windows")
			path = op
		}
		if op == "boot_system" {
			args = append(args, "-alias", "office", "-mode", "restore")
		}
		if run(t.Context(), args, &out) == nil || len(paths) != 0 {
			t.Fatal("missing confirmation", op)
		}
		if err := run(t.Context(), append(args, "-confirm"), &out); err != nil {
			t.Fatal(err)
		}
		if len(paths) != 1 || <-paths != "/api/manage/"+path || (op == "pair") != bytes.Contains(out.Bytes(), []byte("single-use")) {
			t.Fatal(op, out.String())
		}
	}
}

func TestCLI(t *testing.T) {
	dir := t.TempDir()
	cfg, err := manager.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = "127.0.0.1:0"
	client, err := manager.Start(t.Context(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLUSTER_URL", client.URL)
	t.Setenv("CLUSTER_TOKEN", cfg.AdminToken)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"status"}, &out); err != nil || !bytes.Contains(out.Bytes(), []byte(`"terminals"`)) {
		t.Fatal(err, out.String())
	}
	for _, args := range [][]string{{"shutdown", "-ids", "1"}, {"remove", "-ids", "2"}, {"wake", "-ids", "0"}, {"unknown"}} {
		if err := run(t.Context(), args, &out); err == nil {
			t.Fatal(args)
		}
	}
}
