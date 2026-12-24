package snapshotprogress

import "io"

type writer struct {
	output      io.Writer
	done, total int64
	report      func(done, total int64)
}

func Track(output io.Writer, total int64, report func(done, total int64)) io.Writer {
	if report == nil || total <= 0 {
		return output
	}
	report(0, total)
	return &writer{output: output, total: total, report: report}
}

func (output *writer) Write(data []byte) (int, error) {
	count, err := output.output.Write(data)
	output.done += int64(count)
	if count > 0 && err == nil && output.done < output.total {
		output.report(output.done, output.total)
	}
	return count, err
}
