package netboot

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"
)

type Row struct {
	IP, MAC, Stage string
	Progress       int
	ticket         string
	joinDigest     string
	transferred    bool
}

type Enrollment struct {
	Pin      string
	Complete func(context.Context, string, string, string) error
}

type Session struct {
	link       Link
	media      *Media
	listener   net.Listener
	mu         sync.Mutex
	rows       map[string]Row
	issue      error
	cancel     context.CancelFunc
	done       chan struct{}
	slots      chan struct{}
	enrollment Enrollment
	boots      map[string]time.Time
}

type ports struct{ discover, proxy, tftp, http uint16 }

func newSession(link Link, media *Media) *Session {
	return &Session{link: link, media: media, rows: make(map[string]Row), done: make(chan struct{}), slots: make(chan struct{}, 128), boots: make(map[string]time.Time)}
}

func loaders() (map[string][]byte, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(filepath.Dir(executable), "netboot")
	if runtime.GOOS == "linux" {
		dir = "/usr/share/cloudos-cluster/netboot"
	}
	files := make(map[string][]byte)
	for name, digest := range map[string]string{"ipxe.efi": "6095eb23f4173674a3dc124a2a6d3cdeed514172793306a10d525f57b97cdc6a", "undionly.kpxe": "391bfe580ec9f823d046ee390765d6c389f482b9a8b9fae0f90871cd8ff57828"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("缺少 iPXE 引导组件，请重新安装管理端：%w", err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
			return nil, fmt.Errorf("引导组件 %s 校验失败", name)
		}
		files[name] = data
	}
	return files, nil
}

func (link Link) autoexec() []byte {
	return []byte("#!ipxe\ndhcp\nchain " + link.baseURL() + "/boot.ipxe?mac=${netX/mac}\n")
}

func Start(ctx context.Context, link Link, path string) (*Session, error) {
	return StartEnrolled(ctx, link, path, Enrollment{})
}

func StartEnrolled(ctx context.Context, link Link, path string, enrollment Enrollment) (*Session, error) {
	if !link.available() {
		return nil, errors.New("网卡或地址已变化，请重新选择")
	}
	files, err := loaders()
	if err != nil {
		return nil, err
	}
	media, err := OpenMedia(path)
	if err != nil {
		return nil, err
	}
	server := newSession(link, media)
	server.enrollment = enrollment
	files["autoexec.ipxe"] = link.autoexec()
	if err := server.listen(ctx, files, ports{67, 4011, 69, 9844}); err != nil {
		media.Close()
		return nil, err
	}
	return server, nil
}

func (server *Session) listen(parent context.Context, files map[string][]byte, port ports) error {
	if err := parent.Err(); err != nil {
		return err
	}
	link := server.link
	local := link.Prefix.Addr()
	var sockets []*net.UDPConn
	cleanup := func() {
		for _, conn := range sockets {
			conn.Close()
		}
	}
	for index, number := range []uint16{port.discover, port.proxy, port.tftp} {
		bind := local
		if index == 0 && number != 0 {
			bind = netip.IPv4Unspecified()
		}
		conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(bind, number)))
		if err == nil {
			sockets = append(sockets, conn)
			if index < 2 {
				err = enableInfo(conn)
			}
		}
		if err != nil {
			cleanup()
			return fmt.Errorf("UDP %d 初始化失败，请检查端口占用及权限：%w", number, err)
		}
	}
	listener, err := net.Listen("tcp4", netip.AddrPortFrom(local, port.http).String())
	if err != nil {
		cleanup()
		return fmt.Errorf("HTTP 端口 %d 不可用：%w", port.http, err)
	}
	server.listener = listener
	ctx, cancel := context.WithCancel(parent)
	server.cancel = cancel
	httpd := &http.Server{Handler: server, ReadTimeout: 10 * time.Second, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second, WriteTimeout: 30 * time.Minute, MaxHeaderBytes: 8192}
	var workers sync.WaitGroup
	start := func(task func() error) {
		workers.Go(func() {
			if issue := task(); issue != nil && ctx.Err() == nil {
				server.mu.Lock()
				server.issue = issue
				server.mu.Unlock()
				cancel()
			}
		})
	}
	start(func() error { return httpd.Serve(listener) })
	start(func() error { return serveTFTP(ctx, sockets[2], link.Prefix, files, server.stage) })
	for index := range 2 {
		start(func() error { return link.serveProxy(ctx, sockets[index], index == 1, server.proxyBoot) })
	}
	if port.discover != 0 {
		start(func() error {
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-ticker.C:
					if !link.available() {
						return errors.New("网卡断开或地址变化，PXE 已停止")
					}
				}
			}
		})
	}
	go func() {
		<-ctx.Done()
		cleanup()
		httpd.Close()
		listener.Close()
		workers.Wait()
		server.media.Close()
		close(server.done)
	}()
	return nil
}

func (server *Session) Stop() { server.cancel(); <-server.done }

func (server *Session) Failure() error {
	server.mu.Lock()
	defer server.mu.Unlock()
	return server.issue
}

func (server *Session) Rows() []Row {
	server.mu.Lock()
	defer server.mu.Unlock()
	rows := make([]Row, 0, len(server.rows))
	for _, row := range server.rows {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(left, right int) bool { return rows[left].IP+rows[left].MAC < rows[right].IP+rows[right].MAC })
	return rows
}

func (server *Session) proxyBoot(mac, ip string) {
	server.mu.Lock()
	if len(server.boots) < 1024 {
		server.boots[mac] = time.Now()
	}
	server.mu.Unlock()
	server.boot(mac, ip)
}

func (server *Session) boot(mac, ip string) {
	server.mu.Lock()
	defer server.mu.Unlock()
	if ip == "" {
		for _, row := range server.rows {
			if row.MAC == mac {
				return
			}
		}
		if len(server.rows) < 1024 {
			server.rows[mac] = Row{MAC: mac, Stage: "等待 DHCP 分配地址"}
		}
		return
	}
	delete(server.rows, mac)
	row, ok := server.rows[ip]
	if !ok && len(server.rows) >= 1024 {
		return
	}
	if row.MAC != "" && row.MAC != mac {
		row = Row{}
	}
	row.IP, row.MAC = ip, mac
	if row.Stage == "" {
		row.Stage = "等待网络引导"
	}
	server.rows[ip] = row
}

func (server *Session) stage(ip, stage string) {
	server.mu.Lock()
	defer server.mu.Unlock()
	row, ok := server.rows[ip]
	if !ok && len(server.rows) >= 1024 {
		return
	}
	row.IP, row.Stage, row.Progress = ip, stage, 0
	server.rows[ip] = row
}
