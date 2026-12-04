package cli

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/agenttest"
	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/disk"
	"github.com/project-kikkuli/yamnaya/internal/pressure"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

const (
	testChild   = "YM_CLI_TEST_CHILD"
	testRun     = "YM_CLI_TEST_RUN"
	stalledPass = "YM_CLI_TEST_STALLED_PASS"
)

// TestMain keeps ym from rerunning the test binary as a helper, serve or relay, and runs the ym command a testRun copy names.
// Tests never read this host's memory pressure, auth overrides or owner config.
func TestMain(m *testing.M) {
	machineMemory = func(*pressure.Meter) (pressure.Host, error) { return pressure.Host{}, nil }
	for _, key := range profile.SubscriptionOverrides() {
		os.Unsetenv(key)
	}
	if os.Getenv(testChild) != "" {
		dispatchControlFixture()
	}
	if os.Getenv(testRun) != "" {
		if os.Getenv(stalledPass) != "" {
			servePass = func(*core.Core, ...func(core.Board)) error { return exec.Command("sleep", "600").Run() }
		}
		root := NewRoot()
		root.SetArgs(os.Args[1:])
		if root.Execute() != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv(endHelper) != "" {
		runEndHelper()
		os.Exit(0)
	}
	isolated = os.Getenv(isolatedEnv)
	os.Unsetenv(isolatedEnv)
	if isolated != "" {
		endWithParent()
	}
	if os.Getenv(testChild) != "" && isolated == "" {
		os.Exit(0)
	}
	os.Setenv(testChild, "1")
	detach = func(...string) error { return nil }
	flag.Parse()
	parallel := false
	flag.Visit(func(f *flag.Flag) { parallel = parallel || f.Name == "test.parallel" })
	if !parallel {
		flag.Set("test.parallel", strconv.Itoa(isolatedAtOnce))
	}
	code := func() int {
		dir, err := os.MkdirTemp("", "ym-cli-capacity-")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		file := filepath.Join(dir, "free")
		if err := os.WriteFile(file, []byte("0.5\n"), 0o600); err != nil {
			panic(err)
		}
		os.Setenv(disk.FreeFileEnv, file)
		return agenttest.Run(m)
	}()
	os.Exit(code)
}
