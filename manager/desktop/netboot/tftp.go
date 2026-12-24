package netboot

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const tftpMaxTransfers = 16

type tftpRequest struct {
	name    string
	data    []byte
	block   int
	timeout time.Duration
	options []byte
}

func serveTFTP(ctx context.Context, conn *net.UDPConn, prefix netip.Prefix, files map[string][]byte, report func(ip, stage string)) error {
	local := conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
	if !prefix.IsValid() || !local.Is4() || local.IsUnspecified() || local != prefix.Addr() {
		return errors.New("invalid TFTP interface")
	}
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	workers.Go(func() {
		<-ctx.Done()
		conn.SetReadDeadline(time.Now())
	})
	var active sync.Map
	slots := make(chan struct{}, tftpMaxTransfers)
	buffer := make([]byte, 65535)
	for ctx.Err() == nil {
		size, peer, err := conn.ReadFromUDPAddrPort(buffer)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		peer = netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port())
		if !prefix.Contains(peer.Addr()) || peer.Port() == 0 || size < 2 || binary.BigEndian.Uint16(buffer) == 5 {
			continue
		}
		request, failure := parseTFTP(buffer[:size], files)
		if failure != nil {
			conn.WriteToUDPAddrPort(failure, peer)
			continue
		}
		if _, duplicate := active.LoadOrStore(peer, true); duplicate {
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			active.Delete(peer)
			conn.WriteToUDPAddrPort(tftpError(0, "server busy"), peer)
			continue
		}
		workers.Go(func() {
			defer active.Delete(peer)
			defer func() { <-slots }()
			if report != nil {
				report(peer.Addr().String(), "TFTP 请求 "+request.name)
			}
			ok := request.transfer(ctx, local, peer)
			if report != nil && ctx.Err() == nil {
				stage := "TFTP 失败 "
				if ok {
					stage = "TFTP 完成 "
				}
				report(peer.Addr().String(), stage+request.name)
			}
		})
	}
	return nil
}

func tftpError(code byte, message string) []byte {
	return append(append([]byte{0, 5, 0, code}, message...), 0)
}

func parseTFTP(packet []byte, files map[string][]byte) (tftpRequest, []byte) {
	var request tftpRequest
	if len(packet) >= 2 && binary.BigEndian.Uint16(packet) == 2 {
		return request, tftpError(2, "read only")
	}
	if len(packet) < 4 || len(packet) > 512 || binary.BigEndian.Uint16(packet) != 1 || packet[len(packet)-1] != 0 {
		return request, tftpError(4, "invalid request")
	}
	fields := strings.Split(string(packet[2:len(packet)-1]), "\x00")
	if len(fields) < 2 || len(fields)%2 != 0 || !strings.EqualFold(fields[1], "octet") {
		return request, tftpError(4, "expected octet RRQ")
	}
	name := fields[0]
	if name == "" || name == "." || strings.Contains(name, "..") || strings.ContainsAny(name, `/\:`) {
		return request, tftpError(2, "access denied")
	}
	data, found := files[name]
	if !found {
		return request, tftpError(1, "file not found")
	}
	request = tftpRequest{name: name, data: data, block: 512, timeout: time.Second}
	seen := make(map[string]bool)
	for index := 2; index < len(fields); index += 2 {
		key, value := strings.ToLower(fields[index]), fields[index+1]
		if key == "" || value == "" || seen[key] {
			return request, tftpError(8, "invalid option")
		}
		seen[key] = true
		number, err := strconv.ParseUint(value, 10, 16)
		switch key {
		case "blksize":
			if err != nil || number < 8 || number > 65464 {
				return request, tftpError(8, "invalid blksize")
			}
			request.block = min(int(number), 1468)
			value = strconv.Itoa(request.block)
		case "tsize":
			if err != nil || number != 0 {
				return request, tftpError(8, "invalid tsize")
			}
			value = strconv.Itoa(len(data))
		case "timeout":
			if err != nil || number < 1 || number > 255 {
				return request, tftpError(8, "invalid timeout")
			}
			request.timeout = time.Duration(number) * time.Second
		default:
			continue
		}
		if request.options == nil {
			request.options = []byte{0, 6}
		}
		request.options = append(request.options, key+"\x00"+value+"\x00"...)
	}
	return request, nil
}

func (request tftpRequest) transfer(ctx context.Context, local netip.Addr, peer netip.AddrPort) bool {
	conn, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, 0)), net.UDPAddrFromAddrPort(peer))
	if err != nil {
		return false
	}
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		conn.Close()
		close(closed)
	})
	defer func() {
		if stop() {
			conn.Close()
		} else {
			<-closed
		}
	}()
	if request.options != nil && !request.send(ctx, conn, request.options, 0) {
		return false
	}
	packet := make([]byte, request.block+4)
	packet[1] = 3
	for block := uint16(1); ; block++ {
		binary.BigEndian.PutUint16(packet[2:], block)
		size := copy(packet[4:], request.data)
		if !request.send(ctx, conn, packet[:size+4], block) {
			return false
		}
		if size < request.block {
			return true
		}
		request.data = request.data[size:]
	}
}

func (request tftpRequest) send(ctx context.Context, conn *net.UDPConn, packet []byte, block uint16) bool {
	var reply [516]byte
	for attempt := 0; attempt < 5 && ctx.Err() == nil; attempt++ {
		if conn.SetDeadline(time.Now().Add(request.timeout)) != nil {
			return false
		}
		if _, err := conn.Write(packet); err != nil {
			return false
		}
		for {
			size, err := conn.Read(reply[:])
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil || size >= 2 && binary.BigEndian.Uint16(reply[:]) == 5 {
				return false
			}
			if size == 4 && binary.BigEndian.Uint16(reply[:]) == 4 && binary.BigEndian.Uint16(reply[2:]) == block {
				return true
			}
		}
	}
	return false
}
