package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestRestartRecognizesTheSuccessorWithoutMistakingAHeartbeatForAnExec(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		holder, heartbeatPID int
		run, oldRun          string
		free                 bool
		want                 int
	}{
		{"another process takes over", 2, 2, "new", "old", false, 2},
		{"same process re-executes", 1, 1, "new", "old", false, 1},
		{"legacy heartbeat gains execution identity", 1, 1, "new", "", false, 1},
		{"heartbeat advances without restart", 1, 1, "old", "old", false, 0},
		{"another process left a heartbeat", 1, 2, "new", "old", false, 0},
		{"lock becomes free", 1, 1, "old", "old", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			lock, err := os.OpenFile(filepath.Join(dir, "work-service.lock"), os.O_CREATE|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			if _, err = lock.WriteString(strconv.Itoa(tc.holder)); err != nil {
				t.Fatal(err)
			}
			beat, _ := json.Marshal(map[string]any{"pid": tc.heartbeatPID, "run_id": tc.run, "at": time.Now().UTC()})
			if err = os.WriteFile(filepath.Join(dir, "work-service.json"), beat, 0600); err != nil {
				t.Fatal(err)
			}
			if tc.free {
				lock.Close()
			}
			successor, err := awaitServeStop(context.Background(), dir, 1, tc.oldRun, 20*time.Millisecond)
			wantError := !tc.free && tc.want == 0
			if successor != tc.want || (err != nil) != wantError {
				t.Fatalf("successor %d, error %v; want %d, error %v", successor, err, tc.want, wantError)
			}
		})
	}
}
