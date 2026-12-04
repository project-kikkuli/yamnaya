package pressure

import (
	"context"
	"encoding/binary"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	procInfoPID  = 2
	procTaskInfo = 4
	taskInfoSize = 96
	statZombie   = 5
	flagExiting  = 0x2000
)

// Processes reads the process table without forking ps: sysctl lists it and proc_info gives each process's processor
// time. The kernel gives no time or footprint for another user's process, and that process is never reniced.
func Processes(context.Context) ([]Process, error) {
	ks, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	now, me := time.Now(), uint32(os.Geteuid())
	cpu.Lock()
	defer cpu.Unlock()
	seen := make(map[int]cpuMark, len(ks))
	out := make([]Process, 0, len(ks))
	for _, k := range ks {
		p := Process{PID: int(k.Proc.P_pid), PPID: int(k.Eproc.Ppid), Nice: int(k.Proc.P_nice), Started: k.Proc.P_starttime.Sec,
			Command: unix.ByteSliceToString(k.Proc.P_comm[:])}
		p.NiceUnavailable = k.Eproc.Ucred.Uid != me || k.Proc.P_stat == statZombie || k.Proc.P_flag&flagExiting != 0
		if used, ok := processorTime(p.PID); ok {
			mark := cpuMark{started: p.Started, used: used, at: now}
			p.CPU = percent(cpu.marks[p.PID], mark, time.Unix(p.Started, 0))
			seen[p.PID] = mark
		}
		if f, ok := footprint(p.PID); ok {
			p.Memory = f
		}
		out = append(out, p)
	}
	cpu.marks = seen
	return out, nil
}

type cpuMark struct {
	started int64
	used    time.Duration
	at      time.Time
}

var cpu struct {
	sync.Mutex
	marks map[int]cpuMark
}

// percent is the share of one core a process used since its previous mark, or since it started when it has none.
func percent(prev, cur cpuMark, started time.Time) float64 {
	used, since := cur.used, cur.at.Sub(started)
	if prev.started == cur.started && !prev.at.IsZero() && cur.at.After(prev.at) {
		used, since = cur.used-prev.used, cur.at.Sub(prev.at)
	}
	if since <= 0 || used < 0 {
		return 0
	}
	return float64(used) / float64(since) * 100
}

// processorTime reads struct proc_taskinfo, whose user and system time in mach ticks follow two 8-byte sizes.
func processorTime(pid int) (time.Duration, bool) {
	var buf [taskInfoSize]byte
	//lint:ignore SA1019 proc_info has no libSystem wrapper reachable without cgo, and darwin builds of ym cross-compile with CGO_ENABLED=0.
	n, _, errno := unix.Syscall6(unix.SYS_PROC_INFO, procInfoPID, uintptr(pid), procTaskInfo, 0, uintptr(unsafe.Pointer(&buf[0])), taskInfoSize)
	if errno != 0 || n != taskInfoSize {
		return 0, false
	}
	ticks := binary.LittleEndian.Uint64(buf[16:]) + binary.LittleEndian.Uint64(buf[24:])
	return time.Duration(float64(ticks) * nsPerTick()), true
}

var nsPerTick = sync.OnceValue(func() float64 {
	if hz, err := unix.SysctlUint64("hw.tbfrequency"); err == nil && hz > 0 {
		return 1e9 / float64(hz)
	}
	return 1
})
