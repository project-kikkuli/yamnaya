package profile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// claudeStore is where Claude Code keeps a profile's login: its macOS keychain item, else .credentials.json in the root.
type claudeStore struct {
	service string
	file    string
	lockDir string
}

// keychain is the macOS security tool, empty where there is none; tests point it at a fake.
var keychain = func() string {
	if runtime.GOOS == "darwin" {
		return "/usr/bin/security"
	}
	return ""
}()

func storeOf(p Profile) claudeStore {
	service := "Claude Code-credentials"
	secure := ""
	switch {
	case p.ID != "default":
		secure = p.Root
	case p.SecureStorageSet:
		secure = p.SecureStorage
	case p.RootSet:
		secure = p.RootValue
	}
	if secure != "" {
		sum := sha256.Sum256([]byte(secure))
		service += "-" + hex.EncodeToString(sum[:])[:8]
	}
	return claudeStore{service: service, file: filepath.Join(p.Root, ".credentials.json"), lockDir: p.NativeRoot()}
}

func keychainAccount() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

func (s claudeStore) read() ([]byte, bool, error) {
	if keychain != "" {
		out, err := exec.Command(keychain, "find-generic-password", "-a", keychainAccount(), "-s", s.service, "-w").Output()
		if err == nil {
			return bytes.TrimSpace(out), true, nil
		}
	}
	b, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return b, false, err
}

// write saves b where read found the login, as Claude Code does, so the CLI and ym always read the same one.
func (s claudeStore) write(b []byte, inKeychain bool) error {
	if !inKeychain {
		return Write(s.file, b)
	}
	line := fmt.Sprintf("add-generic-password -U -a %q -s %q -X %q\n", keychainAccount(), s.service, hex.EncodeToString(b))
	c := exec.Command(keychain, "-i")
	c.Stdin = strings.NewReader(line)
	// security -i drops longer lines; Claude Code passes such a login in argv too.
	if len(line) > 4000 {
		c = exec.Command(keychain, "add-generic-password", "-U", "-a", keychainAccount(), "-s", s.service, "-X", hex.EncodeToString(b))
	}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain %s: %w: %s", s.service, err, bytes.TrimSpace(out))
	}
	return nil
}

// lock takes the two locks Claude Code holds while it refreshes a login, so ym and the CLI never refresh one login at once;
// false when the CLI holds them now.
func (s claudeStore) lock(now time.Time) (func(), bool) {
	real := s.lockDir
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	var held []string
	release := func() {
		for _, d := range held {
			os.Remove(d)
		}
	}
	for _, d := range []string{filepath.Join(s.lockDir, ".oauth_refresh.lock"), real + ".lock"} {
		if err := os.Mkdir(d, 0o755); err != nil {
			info, statErr := os.Stat(d)
			if !errors.Is(err, os.ErrExist) || statErr != nil || now.Sub(info.ModTime()) < time.Minute || os.Remove(d) != nil || os.Mkdir(d, 0o755) != nil {
				release()
				return nil, false
			}
		}
		held = append(held, d)
	}
	return release, true
}
