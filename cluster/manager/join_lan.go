package manager

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"clouddesktop/shared/autojoin"
)

func joinCertificate(dir string) (tls.Certificate, string, error) {
	path := filepath.Join(dir, "agent-tls.pem")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		now := time.Now()
		leaf := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "CloudOS Cluster"}, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, public, private)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		key, err := x509.MarshalPKCS8PrivateKey(private)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		data = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		_, err = file.Write(data)
		if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
			return tls.Certificate{}, "", err
		}
	} else if err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	digest := sha256.Sum256(cert.Certificate[0])
	return cert, hex.EncodeToString(digest[:]), nil
}

func (srv *server) agentOnly(writer http.ResponseWriter, req *http.Request) {
	local, ok := req.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	remote, err := netip.ParseAddrPort(req.RemoteAddr)
	if !ok || err != nil || req.TLS == nil || !strings.HasPrefix(req.URL.Path, "/api/agent/") || req.URL.Path == "/api/agent/register" || !autojoin.LocalPeer(local.AddrPort().Addr().Unmap(), remote.Addr().Unmap()) {
		writer.WriteHeader(http.StatusForbidden)
		return
	}
	if req.URL.Path == "/api/agent/join" {
		srv.joinHTTP(writer, req)
		return
	}
	srv.ServeHTTP(writer, req)
}

func (srv *server) startLAN(dir string) func() {
	cert, pin, err := joinCertificate(dir)
	if err != nil {
		srv.discoveryError.Store(new("自动接入证书无法读取，请检查管理端数据目录"))
		return nil
	}
	listener, err := net.Listen("tcp4", ":9845")
	if err != nil {
		srv.discoveryError.Store(new("自动接入端口 9845 不可用，请检查是否已启动另一管理端"))
		return nil
	}
	srv.pin = pin
	ctx, cancel := context.WithCancel(srv.ctx)
	endpoint := &http.Server{Handler: http.HandlerFunc(srv.agentOnly), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 8192}
	secure := tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	var workers sync.WaitGroup
	workers.Go(func() {
		if err := endpoint.Serve(secure); err != nil && ctx.Err() == nil {
			cancel()
			srv.discoveryError.Store(new("自动接入服务已停止，请重启管理端"))
		}
	})
	workers.Go(func() {
		for ctx.Err() == nil {
			srv.discoveryError.Store(nil)
			if autojoin.Serve(ctx, pin) == nil || ctx.Err() != nil {
				return
			}
			srv.discoveryError.Store(new("暂时无法发现终端，请检查局域网连接，正在重试"))
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	})
	return func() { cancel(); endpoint.Close(); workers.Wait() }
}
