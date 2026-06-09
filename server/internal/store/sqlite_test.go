package store

import "testing"

func TestSQLiteStorePersistsTerminalTasksImagesAndTemplates(t *testing.T) {
	st := newTestSQLiteStore(t)

	terminal, err := st.RegisterTerminal(RegisterTerminalInput{
		Name:      "pc-01",
		MAC:       "00:11:22:33:44:55",
		IP:        "192.168.1.21",
		Hostname:  "pc-01",
		BootMode:  "UEFI",
		AgentMode: "cloudos",
		CPU:       "Intel i5",
		Memory:    8 * 1024 * 1024 * 1024,
		DiskSize:  256 * 1024 * 1024 * 1024,
	})
	if err != nil {
		t.Fatalf("register terminal: %v", err)
	}
	if terminal.Token == "" {
		t.Fatal("expected terminal token")
	}

	taskID, err := st.CreateTask("reboot", []int64{terminal.ID}, map[string]any{"reason": "test"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	tasks, err := st.ListTasksForToken(terminal.Token)
	if err != nil {
		t.Fatalf("list tasks for token: %v", err)
	}
	if len(tasks) != 1 || tasks[0].TaskID != taskID || tasks[0].Status != "claimed" {
		t.Fatalf("unexpected claimed tasks: %+v", tasks)
	}

	if err := st.UpdateTaskProgress(terminal.Token, taskID, TaskProgressInput{
		Status:   "running",
		Progress: 50,
		Stage:    "rebooting",
		Message:  "rebooting terminal",
	}); err != nil {
		t.Fatalf("update task progress: %v", err)
	}
	taskTargets := st.ListTasks()
	if len(taskTargets) != 1 || taskTargets[0].Progress != 50 || taskTargets[0].Stage != "rebooting" {
		t.Fatalf("unexpected task targets: %+v", taskTargets)
	}

	image, err := st.CreateImage(CreateImageInput{
		Name:           "Windows 10 Office",
		OSType:         "windows10",
		Description:    "Office baseline",
		Version:        "v1",
		Format:         "qcow2",
		FilePath:       "images/win10-office.qcow2",
		VirtualSize:    100,
		ActualSize:     42,
		SHA256:         "abc123",
		BootModes:      "UEFI",
		PartitionTable: "GPT",
	})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	if _, err := st.PublishImage(image.ID); err != nil {
		t.Fatalf("publish image: %v", err)
	}
	versions := st.ListImageVersions()
	if len(versions) != 1 || versions[0].Status != "published" {
		t.Fatalf("unexpected image versions: %+v", versions)
	}

	template, err := st.CreateSystemTemplate(CreateSystemTemplateInput{
		Name:             "Win10 Office",
		OSType:           "windows10",
		ImageVersionID:   versions[0].ID,
		RequiredBootMode: "UEFI",
		MinMemory:        8,
		MinDisk:          256,
		Description:      "Office classroom template",
	})
	if err != nil {
		t.Fatalf("create template: %v", err)
	}
	loaded, ok := st.GetSystemTemplate(template.ID)
	if !ok || loaded.Name != "Win10 Office" {
		t.Fatalf("unexpected template: %+v ok=%v", loaded, ok)
	}
}

func newTestSQLiteStore(t *testing.T) *SQLiteStore {
	t.Helper()
	st, err := OpenSQLite(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Fatalf("close sqlite: %v", err)
		}
	})
	return st
}
