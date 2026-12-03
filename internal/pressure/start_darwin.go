package pressure

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func started(pid int) (int64, error) {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	// The kernel returns no entry for a pid that is gone, which x/sys reports as EIO.
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EIO) || (err == nil && p.Proc.P_pid != int32(pid)) {
		return 0, os.ErrProcessDone
	}
	if err != nil {
		return 0, err
	}
	return p.Proc.P_starttime.Sec, nil
}
