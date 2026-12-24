package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/lancontrol"
	"clouddesktop/cloudos/core/internal/lanservice"
)

func run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sealed-sender", flag.ContinueOnError)
	sourcePath := flags.String("source", "", "local descriptor of already-authorized sealed image regions")
	readonlyBlock := flags.Bool("readonly-block-v0", false, "Linux QA only: allow an exact-size kernel-read-only V0 block device")
	verifySource := flags.Bool("verify-source-only", false, "validate and hash the sealed media without opening any network listener")
	previewOnly := flags.Bool("preview-only", false, "offer V0 metadata only; never authorize or serve image content")
	nic := flags.String("interface", "", "explicit sender interface on the isolated LAN")
	receiver := flags.String("receiver", "", "one receiver IPv4 address on the same LAN")
	fingerprint := flags.String("receiver-pin", "", "receiver fingerprint confirmed on its local console")
	timeout := flags.Duration("timeout", 45*time.Minute, "total run budget, including hashing and transfer")
	verifyTimeout := flags.Duration("verify-timeout", 15*time.Minute, "maximum time for block-source verification before networking")
	if err := flags.Parse(args); err != nil {
		return err
	}
	ip, ipErr := netip.ParseAddr(*receiver)
	pin, pinErr := distchunk.ParseHash(*fingerprint)
	if flags.NArg() != 0 || *sourcePath == "" || *timeout <= 0 || *verifyTimeout <= 0 {
		return errors.New("specify -source and positive timeouts")
	}
	if *verifySource && (*nic != "" || *receiver != "" || *fingerprint != "") {
		return errors.New("source-only check does not take network arguments")
	}
	if *previewOnly && (*verifySource || !*readonlyBlock) {
		return errors.New("preview-only requires the verified read-only block V0 source")
	}
	if !*verifySource && (*nic == "" || ipErr != nil || !ip.Is4() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() ||
		pinErr != nil || pin == (distchunk.Hash{})) {
		return errors.New("specify -source, -interface, one non-loopback -receiver and its locally confirmed -receiver-pin")
	}
	ctx, stop := context.WithTimeout(ctx, *timeout)
	defer stop()
	file, err := os.Open(*sourcePath)
	if err != nil {
		return err
	}
	spec, err := readDescriptor(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	var outputMu sync.Mutex
	encoder := json.NewEncoder(out)
	emit := func(value any) error {
		outputMu.Lock()
		defer outputMu.Unlock()
		return encoder.Encode(value)
	}
	readProgress := func(phase string, completed, total int64, elapsed time.Duration) error {
		return emit(map[string]any{"phase": phase, "bytesRead": completed, "totalBytes": total, "elapsedSeconds": elapsed.Seconds()})
	}
	verifyCtx, finishVerification := context.WithTimeout(ctx, *verifyTimeout)
	backend, err := openBackendWithBlockV0(verifyCtx, spec, *readonlyBlock, readProgress)
	finishVerification()
	if err != nil {
		return err
	}
	defer backend.close()
	if *verifySource {
		return emit(backend.manifest)
	}
	if *previewOnly {
		return offerPreview(ctx, *nic, ip, pin, backend.manifest, emit)
	}
	authorized := true
	service := lanservice.New(lanservice.Config{Backend: backend, Name: "CloudOS sealed QA sender", Authorize: func(system, verb string) error {
		if !authorized || system != spec.SystemID || verb != "send" {
			return errSenderOnly
		}
		authorized = false
		return nil
	}})
	defer service.Close()
	state, err := service.Command(ctx, lancontrol.Request{Verb: "enter", Role: "sender", Interface: *nic})
	for err == nil && state.Phase == "inspecting" {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
			state, err = service.Command(ctx, lancontrol.Request{Verb: "status"})
		}
	}
	if err != nil {
		return err
	}
	if state.Phase != "ready" {
		return fmt.Errorf("sender inspection failed: %s", state.Message)
	}
	if err := emit(state); err != nil {
		return err
	}
	state, err = service.Command(ctx, lancontrol.Request{Verb: "lookup", IP: ip.String()})
	if err != nil {
		return err
	}
	peer, err := confirmedReceiver(state, ip, pin)
	if err != nil {
		return err
	}
	if err := emit(map[string]any{"phase": "receiver-pin-verified", "ip": ip.String(), "fingerprint": peer.Fingerprint}); err != nil {
		return err
	}
	if *readonlyBlock {
		input, err := monitorReads(backend.request.V0.Reader, backend.request.V0.Size, "guest-index", readProgress)
		if err != nil {
			return err
		}
		backend.request.V0.Reader = input
	}
	if _, err := service.Command(ctx, lancontrol.Request{Verb: "send", Topology: "p2p", Peers: []string{peer.ID}}); err != nil {
		return err
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		state, err = service.Command(ctx, lancontrol.Request{Verb: "status"})
		if err != nil {
			return err
		}
		if err := emit(state); err != nil {
			return err
		}
		switch state.Phase {
		case "done":
			return nil
		case "failed", "cancelled":
			return fmt.Errorf("receiver did not confirm installation: %s", state.Message)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func confirmedReceiver(state lancontrol.Snapshot, ip netip.Addr, pin distchunk.Hash) (lancontrol.Peer, error) {
	for _, peer := range state.Peers {
		if peer.IP == ip.String() && peer.Fingerprint == pin.String() && peer.ID == pin.String() {
			return peer, nil
		}
	}
	return lancontrol.Peer{}, errors.New("receiver IP/fingerprint differs from the locally confirmed pair; nothing was offered")
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
