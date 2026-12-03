//go:build !darwin

package pressure

import (
	"context"
	"os"
	"os/exec"
)

func Processes(ctx context.Context) ([]Process, error) {
	cmd := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,ni=,pcpu=,rss=,lstart=,comm=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	procs, err := parseProcesses(string(out))
	for i, p := range procs {
		if f, ok := footprint(p.PID); ok {
			procs[i].Memory = f
		}
	}
	return procs, err
}
