package lanservice

import (
	"context"
	"errors"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

func TestSenderExpiresOnlySilentPeer(t *testing.T) {
	now := time.Now()
	job := &job{ctx: context.Background(), selected: map[string]bool{"active": true, "silent": true, "done": true}}
	sender := &mode{task: job, view: lancontrol.Snapshot{Role: "sender"}, peers: map[string]*member{}}
	for _, id := range []string{"active", "silent", "done"} {
		sender.peers[id] = &member{lastSeen: now.Add(-time.Minute), view: lancontrol.Peer{Phase: "verifying", Completed: 8, Total: 8}}
	}
	sender.peers["done"].view.Phase = "done"
	progress := sender.handlers().Progress
	emit := func(id string, phase string) error {
		return progress(job.ctx, distnet.Peer{Pin: id}, job.session, pack(report{Phase: phase}))
	}
	if err := emit("other", "heartbeat"); !errors.Is(err, distnet.ErrUnauthorized) {
		t.Fatalf("foreign heartbeat: %v", err)
	}
	if err := emit("active", "heartbeat"); err != nil {
		t.Fatal(err)
	}
	finished, failed, wake := sender.peerDeadlines(job, now, time.Minute)
	if finished != 2 || failed != 1 || wake <= 0 || sender.peers["silent"].view.Phase != "failed" {
		t.Fatalf("finished=%d failed=%d wake=%v silent=%+v", finished, failed, wake, sender.peers["silent"].view)
	}
	if active := sender.peers["active"].view; active.Phase != "verifying" || active.Completed != 8 || active.Total != 8 {
		t.Fatalf("heartbeat overwrote transfer progress: %+v", active)
	}
	if err := emit("silent", "receiving"); err == nil || sender.peers["silent"].view.Phase != "failed" {
		t.Fatal("stale progress revived timed-out transfer")
	}
}
