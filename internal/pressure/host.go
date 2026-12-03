package pressure

import (
	"runtime"
	"time"
)

// Host is the machine's memory and processor state at one reading. Level is the kernel's memory pressure: 1 normal,
// 2 warn, 4 critical, 0 when the kernel reports none. Busy is the share of processor time spent busy since the
// previous reading; waiting on disk is not busy. SwapIns is pages read back from swap per second over the last
// SwapWindow. Compressed is the uncompressed size of what the compressor holds, Compressor the memory it occupies.
// Cores is how many processors Busy spreads over.
type Host struct {
	Memory, Free, Swap     uint64
	Compressed, Compressor uint64 `json:",omitempty"`
	Level, Cores           int
	Busy                   float64
	SwapIns                float64 `json:",omitempty"`
}

const SwapWindow = time.Minute

type vmCounts struct{ swapIns, compressed, compressor uint64 }

type swapCount struct {
	at time.Time
	n  uint64
}

// Meter reads the host, keeping the previous processor ticks so Busy covers the time between readings, and a minute
// of swap-in counts so SwapIns does.
type Meter struct {
	busy, total uint64
	swapIns     []swapCount
}

func (m *Meter) Read() (Host, error) {
	h, err := memory()
	if err != nil {
		return h, err
	}
	busy, total, err := ticks()
	if err != nil {
		return h, err
	}
	h.Cores = runtime.NumCPU()
	if m.total > 0 && total > m.total {
		h.Busy = float64(busy-m.busy) / float64(total-m.total)
	}
	m.busy, m.total = busy, total
	v, err := vm()
	if err != nil {
		return h, err
	}
	h.Compressed, h.Compressor = v.compressed, v.compressor
	h.SwapIns = m.swapRate(time.Now(), v.swapIns)
	return h, nil
}

// swapRate records count n at and returns the rate since the oldest count still within SwapWindow of it.
func (m *Meter) swapRate(at time.Time, n uint64) float64 {
	if len(m.swapIns) > 0 && n < m.swapIns[len(m.swapIns)-1].n {
		m.swapIns = nil
	}
	m.swapIns = append(m.swapIns, swapCount{at, n})
	for len(m.swapIns) > 1 && at.Sub(m.swapIns[1].at) >= SwapWindow {
		m.swapIns = m.swapIns[1:]
	}
	base := m.swapIns[0]
	if secs := at.Sub(base.at).Seconds(); secs > 0 {
		return float64(n-base.n) / secs
	}
	return 0
}
