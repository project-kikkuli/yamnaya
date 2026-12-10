package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemdPersistenceReportsWhetherTheTimerWillKeepWorkRunning(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		failed, kept bool
	}{
		{name: "enabled and active", output: "LoadState=loaded\nActiveState=active\nUnitFileState=enabled", kept: true},
		{name: "stopped", output: "LoadState=loaded\nActiveState=inactive\nUnitFileState=enabled"},
		{name: "not enabled across reboot", output: "LoadState=loaded\nActiveState=active\nUnitFileState=disabled"},
		{name: "not installed", output: "LoadState=not-found\nActiveState=inactive\nUnitFileState="},
		{name: "cannot contact user manager", output: "Failed to connect to bus", failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			body := "#!/bin/sh\n[ -n \"$XDG_RUNTIME_DIR\" ] || exit 2\nprintf '%s\\n' '" + tc.output + "'\n"
			if tc.failed {
				body += "exit 1\n"
			}
			if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("XDG_RUNTIME_DIR", "")
			unit, err := systemdPersistence(context.Background(), t.TempDir())
			if (err != nil) != tc.failed || (unit != "") != tc.kept {
				t.Fatalf("unit %q, err %v; want kept %v, failed %v", unit, err, tc.kept, tc.failed)
			}
			if tc.failed && !strings.Contains(err.Error(), tc.output) {
				t.Fatalf("missing actionable error: %v", err)
			}
		})
	}
}
