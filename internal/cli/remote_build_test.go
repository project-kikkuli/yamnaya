package cli

import (
	"os/exec"
	"sync"
	"testing"
)

func TestConcurrentPushesEachBuildYmForAnotherHost(t *testing.T) {
	isolate(t, func(t *testing.T) {
		gobin, err := exec.LookPath("go")
		if err != nil {
			t.Skip("no go toolchain")
		}
		dir := t.TempDir()
		var wg sync.WaitGroup
		for _, arch := range []string{"amd64", "amd64", "arm64"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				bin, err := buildSource(gobin, dir, "linux", arch)
				if err != nil {
					t.Errorf("linux/%s: %v", arch, err)
				} else if len(bin) == 0 {
					t.Errorf("linux/%s: empty ym", arch)
				}
			}()
		}
		wg.Wait()
	})
}
