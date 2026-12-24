package desktopvolume

import (
	"bytes"
	"fmt"
	"io"
)

const restoreGrain = 64 << 10

type restoreTarget interface {
	io.ReaderAt
	io.WriterAt
}

type restoreWriter struct {
	target       restoreTarget
	size, offset int64
	buffer       []byte
}

func newRestoreWriter(target restoreTarget, size int64) *restoreWriter {
	return &restoreWriter{target: target, size: size, buffer: make([]byte, 1<<20)}
}

func (writer *restoreWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > writer.size-writer.offset {
		return 0, fmt.Errorf("restore data exceeds the registered C: size (%d bytes)", writer.size)
	}
	var done int
	for done < len(data) {
		chunk := data[done : done+min(len(data)-done, len(writer.buffer))]
		count, err := writer.compareAndWrite(chunk)
		done += count
		writer.offset += int64(count)
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

func (writer *restoreWriter) compareAndWrite(data []byte) (int, error) {
	current := writer.buffer[:len(data)]
	count, err := writer.target.ReadAt(current, writer.offset)
	if count != len(current) || (err != nil && err != io.EOF) {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, fmt.Errorf("compare C: at byte %d: %w", writer.offset, err)
	}
	if bytes.Equal(current, data) {
		return len(data), nil
	}
	for start := 0; start < len(data); {
		end := min(start+restoreGrain, len(data))
		if bytes.Equal(current[start:end], data[start:end]) {
			start = end
			continue
		}
		for end < len(data) {
			next := min(end+restoreGrain, len(data))
			if bytes.Equal(current[end:next], data[end:next]) {
				break
			}
			end = next
		}
		count, err := writer.target.WriteAt(data[start:end], writer.offset+int64(start))
		if count != end-start && err == nil {
			err = io.ErrShortWrite
		}
		if err != nil {
			return start + count, fmt.Errorf("write C: at byte %d: %w", writer.offset+int64(start), err)
		}
		start = end
	}
	return len(data), nil
}
