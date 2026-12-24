package cloudfleet

import (
	"fmt"
	"strings"

	"clouddesktop/shared/fleet"
)

type samples struct {
	total, idle, rx, tx, uptime uint64
}

func (previous *samples) update(cpu string, total, available, rx, tx, uptime uint64) fleet.Metrics {
	result := fleet.Metrics{UptimeSeconds: uptime}
	if total > 0 && available <= total {
		result.MemoryPercent = 100 * float64(total-available) / float64(total)
	}
	current := samples{rx: rx, tx: tx, uptime: uptime}
	var user, nice, system, idle, wait, irq, soft, steal uint64
	if count, _ := fmt.Sscan(strings.TrimPrefix(cpu, "cpu "), &user, &nice, &system, &idle, &wait, &irq, &soft, &steal); count == 8 {
		current.idle = idle + wait
		current.total = current.idle + user + nice + system + irq + soft + steal
		if previous.total > 0 && current.total > previous.total && current.idle >= previous.idle {
			delta := current.total - previous.total
			result.CPUPercent = 100 * float64(delta-min(delta, current.idle-previous.idle)) / float64(delta)
		}
	}
	if previous.uptime > 0 && uptime > previous.uptime && rx >= previous.rx && tx >= previous.tx {
		result.RXBytesPerSec = (rx - previous.rx) / (uptime - previous.uptime)
		result.TXBytesPerSec = (tx - previous.tx) / (uptime - previous.uptime)
	}
	*previous = current
	return result
}
