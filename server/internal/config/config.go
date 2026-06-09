package config

import (
	"os"
	"strconv"
)

type Config struct {
	ListenAddr          string
	DBPath              string
	ImageRepository     string
	PXERoot             string
	DownloadConcurrency int
}

func Load() Config {
	return Config{
		ListenAddr:          envString("TCI_LISTEN_ADDR", ":8080"),
		DBPath:              envString("TCI_DB_PATH", "data/tci.db"),
		ImageRepository:     envString("TCI_IMAGE_REPOSITORY", "data/images"),
		PXERoot:             envString("TCI_PXE_ROOT", "data/pxe"),
		DownloadConcurrency: envInt("TCI_DOWNLOAD_CONCURRENCY", 8),
	}
}

func envString(key, fallback string) string {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	return value
}

func envInt(key string, fallback int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}
