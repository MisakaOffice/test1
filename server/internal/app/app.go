package app

import (
	"os"
	"path/filepath"

	"clouddesktop/server/internal/api"
	"clouddesktop/server/internal/config"
	"clouddesktop/server/internal/store"
)

func Run() error {
	cfg := config.Load()
	for _, path := range []string{
		filepath.Dir(cfg.DBPath),
		cfg.ImageRepository,
		cfg.PXERoot,
	} {
		if err := os.MkdirAll(path, 0755); err != nil {
			return err
		}
	}

	st, err := store.OpenSQLite(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	router := api.NewRouter(st)
	return router.Run(cfg.ListenAddr)
}
