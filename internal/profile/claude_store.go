package profile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// claudeStore is where Claude Code keeps a profile's login: its macOS keychain item, else .credentials.json in the root. dir is
// the directory Claude Code names the item after and keeps its locks in.
type claudeStore struct {
	service string
	file    string
	dir     string
}

// keychain is the macOS security tool, empty where there is none; tests point it elsewhere.
var keychain = func() string {
	if runtime.GOOS == "darwin" {
		return "/usr/bin/security"
	}
	return ""
}()

const keychainTimeout = 10 * time.Second

// keychainLineMax is the longest line security -i reads whole; it cuts a longer one at 4095 bytes and stores what it kept.
const keychainLineMax = 4000

func storeOf(p Profile) claudeStore {
	dir, hashed := p.Root, false
	switch {
	case p.ID != "default":
		hashed = true
	case p.SecureStorageSet && p.SecureStorage != "":
		dir, hashed = p.SecureStorage, true
	case p.SecureStorageSet:
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	case p.RootSet && p.RootValue != "":
		dir, hashed = p.RootValue, true
	}
	service := "Claude Code-credentials"
	if hashed {
		sum := sha256.Sum256([]byte(dir))
		service += "-" + hex.EncodeToString(sum[:])[:8]
	}
	return claudeStore{service: service, file: filepath.Join(p.Root, ".credentials.json"), dir: dir}
}

var plainAccount = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func keychainAccount() string {
	name := os.Getenv("USER")
	if name == "" {
		if u, err := user.Current(); err == nil {
			name = u.Username
		}
	}
	if !plainAccount.MatchString(name) {
		return "claude-code-user"
	}
	return name
}

func security(stdin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), keychainTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, keychain, args...)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("security %s: %w: %s", args[0], err, bytes.TrimSpace(errb.Bytes()))
	}
	return out, nil
}

func (s claudeStore) read() ([]byte, bool, error) {
	if keychain != "" {
		if out, err := security("", "find-generic-password", "-a", keychainAccount(), "-s", s.service, "-w"); err == nil {
			return unhexed(bytes.TrimSpace(out)), true, nil
		}
	}
	b, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return b, false, err
}

// unhexed undoes find-generic-password -w, which prints a value holding any byte isprint refuses as lowercase hex, two digits a
// byte; a login is JSON, which never reads as hex.
func unhexed(out []byte) []byte {
	if len(out) == 0 || len(out)%2 != 0 || bytes.ContainsFunc(out, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) }) {
		return out
	}
	b, err := hex.DecodeString(string(out))
	if err != nil {
		return out
	}
	return b
}

func quoted(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func (s claudeStore) keychainLine(b []byte) string {
	return fmt.Sprintf("add-generic-password -U -a %s -s %s -w %s\n", quoted(keychainAccount()), quoted(s.service), quoted(string(b)))
}

// write saves b where read found the login. A keychain login goes in on security's stdin while it fits one line, else in its
// arguments as hex, as Claude Code writes it; this user's processes can read the item through security anyway.
func (s claudeStore) write(b []byte, inKeychain bool) error {
	if !inKeychain {
		return Write(s.file, b)
	}
	if line := s.keychainLine(b); len(line) <= keychainLineMax {
		_, err := security(line, "-i")
		return err
	}
	_, err := security("", "add-generic-password", "-U", "-a", keychainAccount(), "-s", s.service, "-X", hex.EncodeToString(b))
	return err
}

// dirLock is a lock Claude Code takes with proper-lockfile: a directory whose mtime its holder renews, and which another process
// may take over once the mtime is older than stale.
type dirLock struct {
	path  string
	stamp time.Time
}

func takeDir(path string, stale time.Duration) (*dirLock, bool) {
	err := os.Mkdir(path, 0o755)
	if errors.Is(err, os.ErrExist) {
		info, statErr := os.Stat(path)
		if statErr != nil || time.Since(info.ModTime()) < stale || os.Remove(path) != nil {
			return nil, false
		}
		err = os.Mkdir(path, 0o755)
	}
	if err != nil {
		return nil, false
	}
	l := &dirLock{path: path}
	return l, l.touch()
}

// touch renews the lock's mtime, false once another process took it over.
func (l *dirLock) touch() bool {
	if !l.stamp.IsZero() {
		info, err := os.Stat(l.path)
		if err != nil || !info.ModTime().Equal(l.stamp) {
			return false
		}
	}
	now := time.Now().Truncate(time.Second)
	if os.Chtimes(l.path, now, now) != nil {
		return false
	}
	info, err := os.Stat(l.path)
	if err != nil {
		return false
	}
	l.stamp = info.ModTime()
	return true
}

// release removes the lock only while it is still the one this process holds.
func (l *dirLock) release() {
	if info, err := os.Stat(l.path); err == nil && info.ModTime().Equal(l.stamp) {
		os.Remove(l.path)
	}
}

// heldLocks renews every lock it holds every few seconds, as proper-lockfile does, until released.
type heldLocks struct {
	mu    sync.Mutex
	locks []*dirLock
	lost  bool
	stop  chan struct{}
	done  chan struct{}
}

func holdLocks() *heldLocks {
	h := &heldLocks{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(h.done)
		t := time.NewTicker(lockRenew)
		defer t.Stop()
		for {
			select {
			case <-h.stop:
				return
			case <-t.C:
				h.mu.Lock()
				for _, l := range h.locks {
					if !l.touch() {
						h.lost = true
					}
				}
				h.mu.Unlock()
			}
		}
	}()
	return h
}

var lockRenew = 5 * time.Second

func (h *heldLocks) add(l *dirLock) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.locks = append(h.locks, l)
}

func (h *heldLocks) intact() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.lost
}

// drop stops renewing l and releases it.
func (h *heldLocks) drop(l *dirLock) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, held := range h.locks {
		if held == l {
			h.locks = append(h.locks[:i], h.locks[i+1:]...)
		}
	}
	l.release()
}

func (h *heldLocks) releaseAll() {
	close(h.stop)
	<-h.done
	for i := len(h.locks) - 1; i >= 0; i-- {
		h.locks[i].release()
	}
}

// refreshLocks takes the two locks Claude Code holds while it refreshes a login; false when the CLI holds one now.
func (s claudeStore) refreshLocks(h *heldLocks) bool {
	real := s.dir
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	for _, path := range []string{filepath.Join(s.dir, ".oauth_refresh.lock"), real + ".lock"} {
		l, ok := takeDir(path, time.Minute)
		if !ok {
			return false
		}
		h.add(l)
	}
	return true
}

// writeLock takes the lock Claude Code holds while it reads, changes and writes its login document, waiting as the CLI does.
func (s claudeStore) writeLock(h *heldLocks) (*dirLock, bool) {
	wait := 100 * time.Millisecond
	for range 11 {
		if l, ok := takeDir(filepath.Join(s.dir, ".storage-write.lock"), 15*time.Second); ok {
			h.add(l)
			return l, true
		}
		time.Sleep(wait)
		wait = min(2*wait, time.Second)
	}
	return nil, false
}
