package manager

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

type Config struct {
	DisableAutoJoin bool   `json:"disable_auto_join,omitempty"`
	Listen          string `json:"listen"`
	PublicURL       string `json:"public_url,omitempty"`
	CertFile        string `json:"cert_file,omitempty"`
	KeyFile         string `json:"key_file,omitempty"`
	AdminToken      string `json:"admin_token"`
	ViewerToken     string `json:"viewer_token"`
	EnrollmentToken string `json:"enrollment_token"`
}

func secret() string           { var raw [32]byte; rand.Read(raw[:]); return hex.EncodeToString(raw[:]) }
func hash(token string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(token))) }
func matches(value, secret string) bool {
	return secret != "" && subtle.ConstantTimeCompare([]byte(value), []byte(secret)) == 1
}

func Load(dir string) (Config, error) {
	var config Config
	if err := os.MkdirAll(dir, 0700); err != nil {
		return config, err
	}
	path := filepath.Join(dir, "cluster.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		config = Config{Listen: "127.0.0.1:9843", AdminToken: secret(), ViewerToken: secret(), EnrollmentToken: secret()}
		data, err = json.MarshalIndent(config, "", "  ")
		if err != nil {
			return config, err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return config, err
		}
		_, err = file.Write(data)
		return config, errors.Join(err, file.Close())
	}
	if err != nil {
		return config, err
	}
	if err = json.Unmarshal(data, &config); err != nil {
		return config, err
	}
	return config, validate(config)
}

func validate(config Config) error {
	seen := map[string]bool{}
	for _, key := range []string{config.AdminToken, config.ViewerToken, config.EnrollmentToken} {
		if len(key) < 32 || seen[key] || strings.ContainsAny(key, " \t\r\n") {
			return errors.New("use three distinct random credentials of at least 32 characters")
		}
		seen[key] = true
	}
	host, _, err := net.SplitHostPort(config.Listen)
	if err != nil {
		return err
	}
	if config.CertFile == "" && (!net.ParseIP(host).IsLoopback() || config.KeyFile != "" || config.PublicURL != "") {
		return errors.New("external listeners require a TLS keypair and public_url")
	}
	if config.CertFile != "" && (config.KeyFile == "" || !strings.HasPrefix(config.PublicURL, "https://")) {
		return errors.New("TLS requires key_file and HTTPS public_url")
	}
	return nil
}

type server struct {
	waiting        sync.Map
	db             *sql.DB
	config         Config
	ctx            context.Context
	pin            string
	discoveryError atomic.Pointer[string]
}

func Standalone(ctx context.Context, dir string) (*Client, error) {
	config, err := Load(dir)
	if err != nil {
		return nil, err
	}
	return StartWithDiscovery(ctx, dir, config)
}

func Start(ctx context.Context, dir string, config Config) (*Client, error) {
	return startServer(ctx, dir, config, false)
}

func StartWithDiscovery(ctx context.Context, dir string, config Config) (*Client, error) {
	return startServer(ctx, dir, config, !config.DisableAutoJoin)
}

func startServer(ctx context.Context, dir string, config Config, discover bool) (*Client, error) {
	if err := validate(config); err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", config.Listen)
	if err != nil {
		return nil, err
	}
	address := "http://" + listener.Addr().String()
	if config.CertFile != "" {
		pair, err := tls.LoadX509KeyPair(config.CertFile, config.KeyFile)
		if err != nil {
			listener.Close()
			return nil, err
		}
		listener = tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
		address = config.PublicURL
	}
	client, err := New(address, config.AdminToken)
	if err != nil {
		listener.Close()
		return nil, err
	}
	db, err := openStore(dir)
	if err != nil {
		listener.Close()
		return nil, err
	}
	handler := &server{db: db, config: config, ctx: ctx}
	var stopLAN func()
	if discover {
		stopLAN = handler.startLAN(dir)
	}
	client.closed = make(chan struct{})
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 16384}
	go func() {
		defer close(client.closed)
		<-ctx.Done()
		if stopLAN != nil {
			stopLAN()
		}
		shutdown, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdown)
		db.Close()
	}()
	go httpServer.Serve(listener)
	return client, nil
}

func Backup(dir, destination string) error {
	if _, err := os.Stat(filepath.Join(dir, "fleet.db")); err != nil {
		return err
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "fleet.db"))
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec("VACUUM INTO ?", destination)
	return err
}

func openStore(dir string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", filepath.Join(dir, "fleet.db"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
	CREATE TABLE IF NOT EXISTS terminal(id INTEGER PRIMARY KEY AUTOINCREMENT, mac TEXT UNIQUE NOT NULL, token TEXT UNIQUE NOT NULL, name TEXT NOT NULL, team TEXT DEFAULT '', seen INTEGER DEFAULT 0, inventory TEXT NOT NULL, metrics TEXT DEFAULT '{}');
	CREATE TABLE IF NOT EXISTS task(id INTEGER PRIMARY KEY AUTOINCREMENT, target INTEGER NOT NULL, kind TEXT NOT NULL, payload TEXT NOT NULL, status TEXT NOT NULL, message TEXT DEFAULT '', progress INTEGER DEFAULT 0, created INTEGER NOT NULL, updated INTEGER NOT NULL);
	CREATE INDEX IF NOT EXISTS todo ON task(target,status,created);
	CREATE TABLE IF NOT EXISTS binding(device INTEGER NOT NULL,instance TEXT NOT NULL,os TEXT NOT NULL,credential TEXT NOT NULL UNIQUE,boot TEXT NOT NULL DEFAULT '',caps TEXT NOT NULL DEFAULT '[]', PRIMARY KEY(device,instance));
	CREATE TABLE IF NOT EXISTS active(device INTEGER PRIMARY KEY,instance TEXT NOT NULL,systems TEXT NOT NULL DEFAULT 'null');
	CREATE TABLE IF NOT EXISTS boot_history(device INTEGER,instance TEXT,boot TEXT,PRIMARY KEY(device,instance,boot));
	CREATE TABLE IF NOT EXISTS pairing(device INTEGER,instance TEXT,os TEXT,code TEXT UNIQUE,expires INTEGER,PRIMARY KEY(device,instance));
	CREATE TABLE IF NOT EXISTS join_queue(id TEXT PRIMARY KEY,proof TEXT UNIQUE NOT NULL,name TEXT NOT NULL,mac TEXT NOT NULL,ip TEXT NOT NULL,os TEXT NOT NULL,instance TEXT NOT NULL,expires INTEGER NOT NULL,approved INTEGER DEFAULT 0,device INTEGER DEFAULT 0);
	CREATE INDEX IF NOT EXISTS join_expiry ON join_queue(expires);
	CREATE TABLE IF NOT EXISTS deploy_pass(digest TEXT PRIMARY KEY,mac TEXT NOT NULL,expires INTEGER NOT NULL);
	CREATE TRIGGER IF NOT EXISTS forget_join AFTER DELETE ON binding BEGIN
	 DELETE FROM join_queue WHERE mac=(SELECT mac FROM terminal WHERE id=OLD.device) AND instance=OLD.instance;
	END;
	CREATE TRIGGER IF NOT EXISTS forget_pending AFTER DELETE ON terminal BEGIN
	 DELETE FROM join_queue WHERE mac=OLD.mac; DELETE FROM deploy_pass WHERE mac=OLD.mac;
	END;
	CREATE TABLE IF NOT EXISTS route(job INTEGER PRIMARY KEY,batch TEXT NOT NULL,device INTEGER NOT NULL,owner TEXT NOT NULL,boot TEXT NOT NULL,step TEXT NOT NULL,expires INTEGER NOT NULL,challenge TEXT NOT NULL DEFAULT '',proof_boot TEXT NOT NULL DEFAULT '');
	CREATE INDEX IF NOT EXISTS route_device ON route(device,expires);
	CREATE TRIGGER IF NOT EXISTS forget_device AFTER DELETE ON terminal BEGIN
	 DELETE FROM binding WHERE device=OLD.id; DELETE FROM active WHERE device=OLD.id;
	 DELETE FROM pairing WHERE device=OLD.id; DELETE FROM boot_history WHERE device=OLD.id;
	END;
	BEGIN IMMEDIATE;
	INSERT INTO binding(device,instance,os,credential) SELECT id,'legacy','guest',token FROM terminal WHERE id NOT IN (SELECT device FROM active);
	INSERT INTO active(device,instance,systems) SELECT id,'legacy','null' FROM terminal WHERE id NOT IN (SELECT device FROM active);
	INSERT INTO route(job,batch,device,owner,boot,step,expires) SELECT id,'',target,'legacy','',kind,created+300000 FROM task WHERE id NOT IN (SELECT job FROM route) AND status IN ('queued','running','opened');
	COMMIT;
	CREATE TABLE IF NOT EXISTS audit(id INTEGER PRIMARY KEY AUTOINCREMENT, stamp INTEGER, actor TEXT, action TEXT, detail TEXT);`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
