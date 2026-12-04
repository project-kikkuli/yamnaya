package cli

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestARestartedYmReapsChildrenThePreviousImageLeft(t *testing.T) {
	// An older image hands over the pids it tracked, an empty list when it tracked none.
	for _, marker := range []string{"1", ""} {
		t.Run("marker "+strconv.Quote(marker), func(t *testing.T) { reapsLeftChildren(t, marker) })
	}
}

func reapsLeftChildren(t *testing.T, marker string) {
	var pids []int
	for _, script := range []string{"exit 0", "sleep 0.3"} {
		c := exec.Command("sh", "-c", script)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		pids = append(pids, c.Process.Pid)
	}
	t.Setenv(restartedEnv, marker)
	AdoptChildren()
	for _, pid := range pids {
		deadline := time.Now().Add(5 * time.Second)
		for {
			out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
			if strings.TrimSpace(string(out)) == "" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("child %d still listed as %q", pid, strings.TrimSpace(string(out)))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}
