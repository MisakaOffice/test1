package landist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

type processResumeConfig struct {
	Manifest                               imagebundle.Manifest
	Base, Child, Working, SenderPin, Ready string
	Port                                   int
}

func TestCoordinatorCrashReceiverProcess(t *testing.T) {
	if os.Getenv("CLOUDOS_FIXTURE_CRASH_CHILD") != "1" {
		return
	}
	var config processResumeConfig
	if err := json.NewDecoder(os.Stdin).Decode(&config); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	backend := &fixtureBackend{local: fixtureImage{base: config.Base, child: config.Child}, exported: config.Manifest,
		working: config.Working, free: fixtureSpace}
	nic := fixtureLoopbackNIC(t)
	receiver := coordinator(t, nic, config.Port, 12, backend)
	state := wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "enter", Role: "receiver", Interface: nic})
	if err := os.WriteFile(config.Ready+".tmp", []byte(state.Fingerprint), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(config.Ready+".tmp", config.Ready); err != nil {
		t.Fatal(err)
	}
	offer := waitCoordinator(t, ctx, receiver, func(s lancontrol.Snapshot) bool { return len(s.Offers) == 1 }).Offers[0]
	if offer.Action != "delta" || offer.Behind != 2 || offer.Fingerprint != config.SenderPin {
		t.Fatalf("wrong offer: %+v", offer)
	}
	wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "accept", OfferID: offer.ID})
	<-ctx.Done()
	t.Fatal("child was not interrupted at checkpoint")
}

func TestCoordinatorDeltaSurvivesProcessKillAndLostReceiptResponse(t *testing.T) {
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	images := fixtureImages(t)
	port := reserveFixturePort(t)
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	backend := makeFixtureBackend(t, images[2])
	originalBase, originalChild := backend.local.base, backend.local.child
	work := t.TempDir()
	var resumed atomic.Bool
	var requests, acknowledgments atomic.Int32
	var first, remaining, redundant atomic.Int64
	var firstHash atomic.Value
	checkpoint := make(chan struct{})
	seed := faultCoordinator(t, nic, port, 11, makeFixtureBackend(t, images[4]), func(handlers distnet.Handlers) distnet.Handlers {
		block, receipt := handlers.Block, handlers.Receipt
		handlers.Block = func(ctx context.Context, peer distnet.Peer, session distnet.Session, hash string) ([]byte, error) {
			restarted := resumed.Load()
			if !restarted {
				if ordinal := requests.Add(1); ordinal >= 2 {
					if ordinal == 2 {
						close(checkpoint)
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}
			}
			data, err := block(ctx, peer, session, hash)
			if err == nil {
				if restarted {
					remaining.Add(int64(len(data)))
					if firstHash.Load() == hash {
						redundant.Add(int64(len(data)))
					}
				} else {
					first.Add(int64(len(data)))
					firstHash.Store(hash)
				}
			}
			return data, err
		}
		handlers.Receipt = func(ctx context.Context, peer distnet.Peer, session distnet.Session, payload []byte) error {
			if err := receipt(ctx, peer, session, payload); err != nil {
				return err
			}
			if acknowledgments.Add(1) == 1 {
				panic(http.ErrAbortHandler)
			}
			return nil
		}
		return handlers
	})
	seedState := wireCommand(t, ctx, seed, lancontrol.Request{Verb: "enter", Role: "sender", Interface: nic})
	ready := filepath.Join(work, "ready")
	config := processResumeConfig{backend.exported, originalBase, originalChild, backend.working, seedState.Fingerprint, ready, port}
	configBytes, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestCoordinatorCrashReceiverProcess$", "-test.timeout=25s")
	command.Env = append(os.Environ(), "CLOUDOS_FIXTURE_CRASH_CHILD=1", "TMPDIR="+work, "TMP="+work, "TEMP="+work)
	command.Stdin = bytes.NewReader(configBytes)
	var detail bytes.Buffer
	command.Stdout, command.Stderr = &detail, &detail
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	var pin []byte
	for limit := time.Now().Add(6 * time.Second); time.Now().Before(limit); time.Sleep(20 * time.Millisecond) {
		if pin, err = os.ReadFile(ready); err == nil {
			break
		}
	}
	if len(pin) != 64 {
		t.Fatalf("child did not publish a fingerprint: %v", err)
	}
	peers := wireCommand(t, ctx, seed, lancontrol.Request{Verb: "lookup", IP: fixtureIPBase + "12"}).Peers
	if len(peers) != 1 || peers[0].Fingerprint != string(pin) {
		t.Fatalf("wrong child identity: %+v", peers)
	}
	wireCommand(t, ctx, seed, lancontrol.Request{Verb: "send", Topology: "p2p", Peers: []string{peers[0].ID}})
	select {
	case <-checkpoint:
	case <-ctx.Done():
		t.Fatal("checkpoint not reached")
	}
	if err = command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var terminated *exec.ExitError
	if err = command.Wait(); !errors.As(err, &terminated) || (runtime.GOOS != "windows" && terminated.ExitCode() >= 0) || (runtime.GOOS == "windows" && terminated.ExitCode() != 1) {
		t.Fatalf("not signal-terminated: %v %s", err, detail.String())
	}
	if _, err = os.Stat(filepath.Join(backend.working, "chunks.state")); err != nil {
		t.Fatal(err)
	}
	if err = checkFixtureImages(originalBase, originalChild, config.Manifest); err != nil {
		t.Fatalf("old r1 changed after crash: %v", err)
	}
	wireCommand(t, ctx, seed, lancontrol.Request{Verb: "leave"})
	resumed.Store(true)
	receiver := coordinator(t, nic, port, 12, backend)
	enterFaultPair(t, ctx, seed, receiver, nic)
	offer := sendFaultOffer(t, ctx, seed, receiver)
	if offer.Behind != 2 || offer.Action != "delta" {
		t.Fatalf("wrong resumed offer: %+v", offer)
	}
	complete := func(s lancontrol.Snapshot) bool { return s.Phase == "done" }
	waitCoordinator(t, ctx, receiver, complete)
	waitCoordinator(t, ctx, seed, complete)
	want := deltaFor(t, images[4], images[2]).DownloadBytes
	backend.mutex.Lock()
	defer backend.mutex.Unlock()
	head, _ := images[4].history.Latest()
	if first.Load() <= 0 || remaining.Load() <= 0 || first.Load()+remaining.Load() != want || redundant.Load() != 0 || acknowledgments.Load() != 2 || backend.commits != 1 || !backend.installed.Bootable || backend.installed.ReleaseID != head.ID || backend.local.base != originalBase {
		t.Fatalf("unexpected recovered state: %d+%d want %d redundant=%d deliveries=%d commits=%d receipt=%+v", first.Load(), remaining.Load(), want, redundant.Load(), acknowledgments.Load(), backend.commits, backend.installed)
	}
	if err = checkFixtureImages(backend.local.base, backend.local.child, backend.exported); err != nil {
		t.Fatal(err)
	}
	t.Logf("r1→r3: first=%d resumed=%d refetched=%d total=%d commits=%d receiptDeliveries=%d release=%s", first.Load(), remaining.Load(), redundant.Load(), want, backend.commits, acknowledgments.Load(), head.ID)
}
