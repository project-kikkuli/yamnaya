package cli

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/project-kikkuli/yamnaya/internal/tui"
)

// restartedEnv marks a ym that replaced itself by exec; children the old image started outlive their waiters there.
const restartedEnv = "YM_CHILDREN"

// AdoptChildren reaps, in a restarted ym, every child the previous image left running or already exited, before this image starts any.
func AdoptChildren() {
	if _, restarted := os.LookupEnv(restartedEnv); !restarted {
		return
	}
	os.Unsetenv(restartedEnv)
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, pidErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		if pidErr != nil || parentErr != nil || parent != os.Getpid() {
			continue
		}
		go func() {
			var ws syscall.WaitStatus
			syscall.Wait4(pid, &ws, 0, nil)
		}()
	}
}

// Restart replaces this process with the ym now on disk, keeping its pid, args and environment.
func Restart() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(self, os.Args, append(os.Environ(), restartedEnv+"=1", tui.RestartedEnv+"=1"))
}

// serveLockEnv hands a restarting ym serve's lock to its new image, so no other ym starts a second serve while the new one loads.
const serveLockEnv = "YM_SERVE_LOCK_FD"

// keepServeLockAcrossExec leaves a duplicate of lock's descriptor open across exec and names it for the next image. The duplicate
// shares the lock, so the lock stays held when lock itself closes.
func keepServeLockAcrossExec(lock *os.File) error {
	fd, err := syscall.Dup(int(lock.Fd()))
	if err != nil {
		return err
	}
	return os.Setenv(serveLockEnv, strconv.Itoa(fd))
}

// inheritedServeLock is the serve lock at path a previous image of this ym serve still holds for it, or nil.
func inheritedServeLock(path string) *os.File {
	v := os.Getenv(serveLockEnv)
	os.Unsetenv(serveLockEnv)
	fd, err := strconv.Atoi(v)
	if err != nil {
		return nil
	}
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), path)
	have, err := f.Stat()
	if want, wantErr := os.Stat(path); err != nil || wantErr != nil || !os.SameFile(have, want) || syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil
	}
	return f
}
