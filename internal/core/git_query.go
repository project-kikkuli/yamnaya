package core

import (
	"context"
	"os/exec"
	"time"
)

// gitQueryLimit bounds a read-only git query, so one git stalled on a loaded disk ends instead of holding up a serve pass.
var gitQueryLimit = time.Minute

func gitQuery(args ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), gitQueryLimit)
	time.AfterFunc(gitQueryLimit, cancel)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.WaitDelay = 5 * time.Second
	return cmd
}
