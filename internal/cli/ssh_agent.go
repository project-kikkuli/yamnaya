package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func RestoreSSHAgent() {
	if runtime.GOOS == "darwin" {
		restoreSSHAgent()
	}
}

func restoreSSHAgent() {
	if os.Getenv("SSH_AUTH_SOCK") != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "launchctl", "print", fmt.Sprintf("gui/%d/com.openssh.ssh-agent", os.Getuid())).Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " => ")
		if !ok || key != "SSH_AUTH_SOCK" {
			continue
		}
		info, err := os.Stat(value)
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			return
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if ok && owner.Uid == uint32(os.Getuid()) {
			_ = os.Setenv("SSH_AUTH_SOCK", value)
		}
		return
	}
}
