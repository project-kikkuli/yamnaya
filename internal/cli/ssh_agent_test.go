package cli

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingSSHAgentUsesTheLoginSessionsSocketWithoutReplacingAnExplicitAgent(t *testing.T) {
	dir, err := os.MkdirTemp("", "ym-ssh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, tc := range []struct {
		name, current, discovered, want string
	}{
		{"missing agent", "", socket, socket},
		{"explicit forwarded agent", "/forwarded/s", socket, "/forwarded/s"},
		{"no login socket", "", filepath.Join(dir, "missing"), ""},
		{"not a socket", "", dir, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			body := "#!/bin/sh\nprintf '%s\\n' 'inherited environment = {' ' SSH_AUTH_SOCK => " + tc.discovered + "' '}'\n"
			if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("SSH_AUTH_SOCK", tc.current)
			restoreSSHAgent()
			if got := os.Getenv("SSH_AUTH_SOCK"); got != tc.want {
				t.Fatalf("agent %q, want %q", got, tc.want)
			}
		})
	}
}
