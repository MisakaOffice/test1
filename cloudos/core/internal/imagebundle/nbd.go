package imagebundle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	nbdOptionMagic = 0x49484156454F5054
	nbdReplyMagic  = 0x0003e889045565a9
	nbdReadOnly    = 3
	nbdMaxRead     = 32 << 20
)

func serveNBD(ctx context.Context, listener net.Listener, exportName string, view rawView) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		err = nbdConnection(conn, exportName, view)
		stop()
		_ = conn.Close()
		if err != nil || ctx.Err() != nil {
			return err
		}
	}
}

func nbdConnection(conn net.Conn, exportName string, view rawView) error {
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	hello := be.AppendUint64([]byte("NBDMAGIC"), nbdOptionMagic)
	if _, err := conn.Write(be.AppendUint16(hello, 3)); err != nil {
		return err
	}
	var flags [4]byte
	if _, err := io.ReadFull(conn, flags[:]); err != nil {
		return err
	}
	client := be.Uint32(flags[:])
	if client&1 == 0 || client&^uint32(3) != 0 {
		return fmt.Errorf("unsupported NBD client flags")
	}
	for attempts := 0; attempts < 32; attempts++ {
		var request [16]byte
		if _, err := io.ReadFull(conn, request[:]); err != nil {
			return err
		}
		option, length := be.Uint32(request[8:]), be.Uint32(request[12:])
		if be.Uint64(request[:]) != nbdOptionMagic || length > 4096 {
			return fmt.Errorf("invalid NBD negotiation")
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(conn, body); err != nil {
			return err
		}
		reply := func(kind uint32, body []byte) error {
			data := be.AppendUint64(nil, nbdReplyMagic)
			data = be.AppendUint32(data, option)
			data = be.AppendUint32(data, kind)
			_, err := conn.Write(append(be.AppendUint32(data, uint32(len(body))), body...))
			return err
		}
		switch option {
		case 1:
			if string(body) != exportName {
				return fmt.Errorf("unknown NBD export")
			}
			info := be.AppendUint16(be.AppendUint64(nil, uint64(view.size)), nbdReadOnly)
			if client&2 == 0 {
				info = append(info, make([]byte, 124)...)
			}
			if _, err := conn.Write(info); err != nil {
				return err
			}
			return nbdTransmit(conn, view)
		case 2:
			return reply(1, nil)
		case 6, 7:
			nameLen := uint32(len(exportName))
			if length < 6+nameLen || be.Uint32(body) != nameLen || string(body[4:4+nameLen]) != exportName ||
				length != 6+nameLen+uint32(be.Uint16(body[4+nameLen:]))*2 {
				if err := reply(0x80000006, nil); err != nil {
					return err
				}
				continue
			}
			info := be.AppendUint64(be.AppendUint16(nil, 0), uint64(view.size))
			if err := reply(3, be.AppendUint16(info, nbdReadOnly)); err != nil {
				return err
			}
			block := be.AppendUint32(be.AppendUint16(nil, 3), 512)
			block = be.AppendUint32(block, Alignment)
			if err := reply(3, be.AppendUint32(block, nbdMaxRead)); err != nil {
				return err
			}
			if err := reply(1, nil); err != nil {
				return err
			}
			if option == 7 {
				return nbdTransmit(conn, view)
			}
		default:
			if err := reply(0x80000001, nil); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("too many NBD negotiation options")
}

func nbdTransmit(conn net.Conn, view rawView) error {
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return err
	}
	var request [28]byte
	var response [16]byte
	be.PutUint32(response[:], 0x67446698)
	var buffer []byte
	var reported uint64
	for {
		if _, err := io.ReadFull(conn, request[:]); err != nil {
			return err
		}
		if be.Uint32(request[:]) != 0x25609513 {
			return fmt.Errorf("invalid NBD request magic")
		}
		command, flags := be.Uint16(request[6:]), be.Uint16(request[4:])
		if command == 2 {
			return nil
		}
		if command != 0 {
			be.PutUint32(response[4:], 1)
			copy(response[8:], request[8:16])
			_, err := conn.Write(response[:])
			if err != nil {
				return err
			}
			return fmt.Errorf("NBD view refused a non-read command")
		}
		offset, length := be.Uint64(request[16:]), uint64(be.Uint32(request[24:]))
		if flags != 0 || length == 0 || length > nbdMaxRead || offset%512 != 0 || length%512 != 0 ||
			offset > uint64(view.size) || length > uint64(view.size)-offset {
			return fmt.Errorf("NBD read out of range")
		}
		if uint64(cap(buffer)) < length {
			buffer = make([]byte, length)
		}
		if err := readAt(view, buffer[:length], int64(offset)); err != nil {
			return err
		}
		copy(response[8:], request[8:16])
		if _, err := conn.Write(response[:]); err != nil {
			return err
		}
		if _, err := conn.Write(buffer[:length]); err != nil {
			return err
		}
		if end := offset + length; end > reported {
			reported = end
			if view.progress != nil {
				view.progress(int64(reported))
			}
		}
	}
}

func runEncoder(ctx context.Context, tool, destination string, view rawView) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	name := hex.EncodeToString(token[:])
	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	finished := make(chan error, 1)
	go func() { finished <- serveNBD(serveCtx, listener, name, view) }()
	err = runQEMU(ctx, tool, "convert", "-m", "1", "-f", "raw", "-O", "qcow2", "-o", "compat=1.1,compression_type=zlib,lazy_refcounts=off", "-c",
		"nbd://"+listener.Addr().String()+"/"+name, destination)
	stop()
	_ = listener.Close()
	serverErr := <-finished
	if err != nil && serverErr != nil && ctx.Err() == nil {
		return fmt.Errorf("%w (read-only NBD: %v)", err, serverErr)
	}
	return err
}
