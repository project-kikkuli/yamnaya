package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

func TestAnInstallKeepsItsBytesPrivateUntilItReplacesTheExecutable(t *testing.T) {
	for _, backup := range []bool{false, true} {
		for _, action := range []string{"install", "probe"} {
			t.Run(fmt.Sprintf("backup=%v/%s", backup, action), func(t *testing.T) {
				dir := t.TempDir()
				target, other, pipe := filepath.Join(dir, "ym"), filepath.Join(dir, "other"), filepath.Join(dir, "stream")
				if out, err := exec.Command("mkfifo", pipe).CombinedOutput(); err != nil {
					t.Fatalf("mkfifo: %v: %s", err, out)
				}
				old := []byte("old executable")
				second := bytes.Repeat([]byte("b"), 9<<20)
				prefix, suffix := bytes.Repeat([]byte("a"), 8<<20), bytes.Repeat([]byte("z"), 1<<20)
				if err := os.WriteFile(target, old, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(other, second, 0o755); err != nil {
					t.Fatal(err)
				}
				release := make(chan struct{})
				var once sync.Once
				finish := func() { once.Do(func() { close(release) }) }
				defer finish()
				prefixWritten, writerDone := make(chan error, 1), make(chan error, 1)
				go func() {
					w, err := os.OpenFile(pipe, os.O_WRONLY, 0)
					if err != nil {
						prefixWritten <- err
						writerDone <- err
						return
					}
					_, err = w.Write(prefix)
					prefixWritten <- err
					<-release
					if err == nil {
						_, err = w.Write(suffix)
					}
					if closeErr := w.Close(); err == nil {
						err = closeErr
					}
					writerDone <- err
				}()
				installed := make(chan error, 1)
				go func() { installed <- replaceBinary(pipe, target, backup) }()
				if err := <-prefixWritten; err != nil {
					t.Fatal(err)
				}
				wantBetween := old
				if action == "install" {
					if err := replaceBinary(other, target, backup); err != nil {
						t.Fatal(err)
					}
					wantBetween = second
				} else if err := writable(target); err != nil {
					t.Fatal(err)
				}
				between, err := os.ReadFile(target)
				if err != nil || !bytes.Equal(between, wantBetween) {
					t.Fatalf("published an incomplete executable while a writer is held: bytes=%d err=%v", len(between), err)
				}
				finish()
				if err := <-writerDone; err != nil {
					t.Fatal(err)
				}
				if err := <-installed; err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(target)
				if want := append(prefix, suffix...); err != nil || !bytes.Equal(got, want) {
					t.Fatalf("concurrent action spliced the installed executable: bytes=%d err=%v", len(got), err)
				}
				if backup {
					got, err := os.ReadFile(target + ".bak")
					if err != nil || !bytes.Equal(got, wantBetween) {
						t.Fatalf("backup lost the previous whole executable: bytes=%d err=%v", len(got), err)
					}
				}
			})
		}
	}
}
