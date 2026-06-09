package config

import (
	"testing"
)

func TestLoadUsesDefaultsWhenEnvironmentIsEmpty(t *testing.T) {
	t.Setenv("TCI_LISTEN_ADDR", "")
	t.Setenv("TCI_DB_PATH", "")
	t.Setenv("TCI_IMAGE_REPOSITORY", "")
	t.Setenv("TCI_PXE_ROOT", "")
	t.Setenv("TCI_DOWNLOAD_CONCURRENCY", "")

	cfg := Load()

	if cfg.ListenAddr != ":8080" {
		t.Fatalf("unexpected listen addr: %s", cfg.ListenAddr)
	}
	if cfg.DBPath != "data/tci.db" {
		t.Fatalf("unexpected db path: %s", cfg.DBPath)
	}
	if cfg.ImageRepository != "data/images" {
		t.Fatalf("unexpected image repository: %s", cfg.ImageRepository)
	}
	if cfg.PXERoot != "data/pxe" {
		t.Fatalf("unexpected pxe root: %s", cfg.PXERoot)
	}
	if cfg.DownloadConcurrency != 8 {
		t.Fatalf("unexpected concurrency: %d", cfg.DownloadConcurrency)
	}
}

func TestLoadReadsEnvironmentOverrides(t *testing.T) {
	t.Setenv("TCI_LISTEN_ADDR", ":9090")
	t.Setenv("TCI_DB_PATH", "runtime/tci.db")
	t.Setenv("TCI_IMAGE_REPOSITORY", "runtime/images")
	t.Setenv("TCI_PXE_ROOT", "runtime/pxe")
	t.Setenv("TCI_DOWNLOAD_CONCURRENCY", "12")

	cfg := Load()

	if cfg.ListenAddr != ":9090" {
		t.Fatalf("unexpected listen addr: %s", cfg.ListenAddr)
	}
	if cfg.DBPath != "runtime/tci.db" {
		t.Fatalf("unexpected db path: %s", cfg.DBPath)
	}
	if cfg.ImageRepository != "runtime/images" {
		t.Fatalf("unexpected image repository: %s", cfg.ImageRepository)
	}
	if cfg.PXERoot != "runtime/pxe" {
		t.Fatalf("unexpected pxe root: %s", cfg.PXERoot)
	}
	if cfg.DownloadConcurrency != 12 {
		t.Fatalf("unexpected concurrency: %d", cfg.DownloadConcurrency)
	}
}
