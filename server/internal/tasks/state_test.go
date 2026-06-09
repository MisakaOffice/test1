package tasks

import "testing"

func TestCanTransitionAllowsExpectedTaskLifecycle(t *testing.T) {
	cases := []struct {
		from TaskStatus
		to   TaskStatus
	}{
		{StatusPending, StatusClaimed},
		{StatusClaimed, StatusRunning},
		{StatusRunning, StatusSucceeded},
		{StatusRunning, StatusFailed},
		{StatusRunning, StatusCancelled},
		{StatusFailed, StatusRetrying},
		{StatusRetrying, StatusClaimed},
	}

	for _, tc := range cases {
		if !CanTransition(tc.from, tc.to) {
			t.Fatalf("expected transition %s -> %s to be allowed", tc.from, tc.to)
		}
	}
}

func TestCanTransitionRejectsInvalidTaskLifecycle(t *testing.T) {
	cases := []struct {
		from TaskStatus
		to   TaskStatus
	}{
		{StatusPending, StatusSucceeded},
		{StatusSucceeded, StatusRunning},
		{StatusCancelled, StatusClaimed},
		{StatusClaimed, StatusSucceeded},
	}

	for _, tc := range cases {
		if CanTransition(tc.from, tc.to) {
			t.Fatalf("expected transition %s -> %s to be rejected", tc.from, tc.to)
		}
	}
}

func TestIsKnownTypeAcceptsMVPTaskTypes(t *testing.T) {
	for _, taskType := range []TaskType{
		TypeInstallCloudOS,
		TypeRegisterTerminal,
		TypeCaptureImage,
		TypePredownloadImage,
		TypeApplySystemTemplate,
		TypeRestoreSystem,
		TypeReboot,
		TypeShutdown,
		TypeEnterCloudOS,
		TypeCollectLogs,
	} {
		if !IsKnownType(taskType) {
			t.Fatalf("expected %s to be known", taskType)
		}
	}
}

func TestIsKnownTypeRejectsUnknownType(t *testing.T) {
	if IsKnownType(TaskType("format_disk")) {
		t.Fatal("unexpectedly accepted unknown task type")
	}
}
