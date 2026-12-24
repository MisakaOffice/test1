package netboot

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"clouddesktop/shared/autojoin"
	"clouddesktop/shared/fleet"
)

func (server *Session) ServeHTTP(output http.ResponseWriter, req *http.Request) {
	peer, err := netip.ParseAddrPort(req.RemoteAddr)
	if err != nil || !server.link.allows(peer.Addr()) {
		output.WriteHeader(http.StatusForbidden)
		return
	}
	select {
	case server.slots <- struct{}{}:
		defer func() { <-server.slots }()
	default:
		output.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ip := peer.Addr().String()
	output.Header().Set("Cache-Control", "no-store")
	if ticket, found := strings.CutPrefix(req.URL.Path, "/report/"); found && req.Method == http.MethodPost {
		server.receipt(output, req, ip, ticket)
		return
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		output.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if req.URL.Path == "/boot.ipxe" {
		var identity string
		if mac, err := net.ParseMAC(req.URL.Query().Get("mac")); err == nil && len(mac) == 6 && req.Method == http.MethodGet {
			identity = mac.String()
			server.boot(mac.String(), ip)
		}
		server.script(output, ip, identity, req.Method == http.MethodGet)
		return
	}
	name, ok := strings.CutPrefix(req.URL.Path, "/live/")
	file, exists := server.media.File(name)
	if !ok || !exists {
		http.NotFound(output, req)
		return
	}
	output.Header().Set("Content-Type", "application/octet-stream")
	if req.Method == http.MethodHead {
		http.ServeContent(output, req, name, time.Time{}, file)
		return
	}
	stage := "传输 " + name
	server.stage(ip, stage)
	server.mu.Lock()
	bootTicket := server.rows[ip].ticket
	server.mu.Unlock()
	writer := &transferWriter{ResponseWriter: output, total: file.Size(), last: -1}
	writer.update = func(percent int) {
		server.mu.Lock()
		defer server.mu.Unlock()
		row := server.rows[ip]
		if row.Stage != stage || row.ticket != bootTicket {
			return
		}
		row.Progress = percent
		if percent == 100 && name == "filesystem.squashfs" {
			row.transferred = true
			row.Stage = "传输完成，等待终端"
		}
		if percent < 0 {
			row.Stage = "传输中断：" + name
			row.Progress = 0
		}
		server.rows[ip] = row
	}
	http.ServeContent(writer, req, name, time.Time{}, file)
	if writer.last != 100 && writer.status != http.StatusPartialContent {
		writer.update(-1)
	}
}

type transferWriter struct {
	http.ResponseWriter
	written, total int64
	last, status   int
	update         func(int)
}

func (writer *transferWriter) WriteHeader(status int) {
	writer.status = status
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *transferWriter) Write(data []byte) (int, error) {
	count, err := writer.ResponseWriter.Write(data)
	if writer.status == http.StatusOK || writer.status == http.StatusPartialContent {
		writer.written += int64(count)
		percent := int(writer.written * 100 / writer.total)
		if percent != writer.last && percent <= 100 {
			writer.last = percent
			writer.update(percent)
		}
	}
	return count, err
}

func (server *Session) script(output http.ResponseWriter, ip, identity string, record bool) {
	ticket := rand.Text()
	extra := ""
	if record {
		server.mu.Lock()
		row, known := server.rows[ip]
		if !known && len(server.rows) >= 1024 {
			server.mu.Unlock()
			output.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		row.IP, row.Stage, row.Progress, row.ticket = ip, "iPXE 引导", 0, ticket
		row.transferred, row.joinDigest = false, ""
		if identity != "" && identity == row.MAC && time.Since(server.boots[identity]) < 5*time.Minute && server.enrollment.Complete != nil && fleet.ValidDigest(server.enrollment.Pin) {
			join := autojoin.NewSecret()
			row.joinDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(join)))
			extra = " cloudos.manager=" + server.enrollment.Pin + " cloudos.join=" + join
		}
		server.rows[ip] = row
		server.mu.Unlock()
	}
	output.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(output, `#!ipxe
kernel %s/live/vmlinuz initrd=initrd.img boot=live components ip=dhcp BOOTIF=01-${netX/mac:hexhyp} hostname=cloudos username=tci live-config.noroot live-config.nottyautologin cloudos.pxe=1 cloudos.report=%s%s fetch=%s/live/filesystem.squashfs
initrd --name initrd.img %s/live/initrd.img
boot
`, server.link.baseURL(), ticket, extra, server.link.baseURL(), server.link.baseURL())
}

func (server *Session) receipt(output http.ResponseWriter, req *http.Request, ip, ticket string) {
	data, err := io.ReadAll(io.LimitReader(req.Body, 32))
	stage := map[string]string{"ready": "已进入安装选单", "installing": "正在安装", "installed": "安装完成（终端回报）", "failed": "安装失败（终端回报）"}[string(data)]
	if stage == "" || err != nil {
		output.WriteHeader(http.StatusBadRequest)
		return
	}
	server.mu.Lock()
	row := server.rows[ip]
	if ticket == "" || ticket != row.ticket || string(data) == "installed" && row.joinDigest != "" && !row.transferred {
		server.mu.Unlock()
		output.WriteHeader(http.StatusForbidden)
		return
	}
	if string(data) != "ready" || row.Stage == "传输完成，等待终端" {
		row.Stage = stage
	}
	if string(data) == "installed" {
		row.ticket = ""
	}
	server.rows[ip] = row
	server.mu.Unlock()
	if string(data) == "installed" && row.joinDigest != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 3*time.Second)
		defer cancel()
		if err := server.enrollment.Complete(ctx, server.enrollment.Pin, row.MAC, row.joinDigest); err != nil {
			server.mu.Lock()
			if server.rows[ip].joinDigest == row.joinDigest {
				row.Stage = "已安装，请在待接入列表批准"
				server.rows[ip] = row
			}
			server.mu.Unlock()
		}
	}
	output.WriteHeader(http.StatusNoContent)
}
