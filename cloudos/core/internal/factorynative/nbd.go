package factorynative

import (
	"bufio"
	"errors"
	"io"
)

func serveReadOnly(input io.Reader, output io.Writer, view *io.SectionReader) error {
	const requestMagic, replyMagic, maxRequest = 0x25609513, 0x67446698, 16 * mib
	const ioError, invalid, readOnly = 5, 22, 30
	var request [28]byte
	var reply [16]byte
	var buffer []byte
	socket := bufio.NewReader(input)
	be.PutUint32(reply[:], replyMagic)
	for {
		if _, err := io.ReadFull(socket, request[:]); err != nil {
			return err
		}
		if be.Uint32(request[:]) != requestMagic {
			return errors.New("invalid NBD request magic")
		}
		command, address, count := be.Uint32(request[4:]), be.Uint64(request[16:]), uint64(be.Uint32(request[24:]))
		if command == 2 && count == 0 {
			return nil
		}
		copy(reply[8:], request[8:16])
		var status uint32
		var data []byte
		switch {
		case command != 0:
			status = readOnly
		case count == 0 || count > maxRequest || address > uint64(view.Size()) || count > uint64(view.Size())-address:
			status = invalid
		default:
			if uint64(cap(buffer)) < count {
				buffer = make([]byte, count)
			}
			if err := readAt(view, buffer[:count], address); err != nil {
				status = ioError
			} else {
				data = buffer[:count]
			}
		}
		be.PutUint32(reply[4:], status)
		if err := writeAll(output, reply[:]); err != nil {
			return err
		}
		if err := writeAll(output, data); err != nil {
			return err
		}
		if command != 0 {
			return errors.New("non-read request on the read-only NBD view")
		}
	}
}

func writeAll(writer io.Writer, data []byte) error {
	if count, err := writer.Write(data); err != nil {
		return err
	} else if count != len(data) {
		return io.ErrShortWrite
	}
	return nil
}
