package agy

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

const Name = "agy"

type State struct {
	Session      string      `json:"session"`
	Conversation string      `json:"conversation"`
	PID          int         `json:"pid"`
	Socket       string      `json:"socket"`
	Cwd          string      `json:"cwd"`
	Status       core.Status `json:"status"`
	Updated      time.Time   `json:"updated"`
	Error        string      `json:"error,omitempty"`
	Facts        core.Facts  `json:"facts"`
}

type Adapter struct{ Dir, Bin string }

func New(dir string) *Adapter {
	bin := os.Getenv("YAMNAYA_AGY_BIN")
	if bin == "" {
		bin = "agy"
	}
	return &Adapter{Dir: filepath.Join(dir, "agy"), Bin: bin}
}
func (a *Adapter) Name() string { return Name }
func (a *Adapter) Owns(p proc.Proc) bool {
	args := p.Params()
	self, _ := os.Executable()
	if p.Command() != "ym" && p.Command() != filepath.Base(self) {
		return false
	}
	return len(args) > 1 && args[0] == "control" && args[1] == Name
}
func (a *Adapter) SessionID(p proc.Proc) string {
	if !a.Owns(p) {
		return ""
	}
	args := p.Params()
	for i, arg := range args {
		if arg == "--session" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}
func (a *Adapter) Read(id string) (State, error) {
	if !validID(id) {
		return State{}, fmt.Errorf("invalid Antigravity session identity")
	}
	raw, err := os.ReadFile(filepath.Join(a.Dir, id+".json"))
	var st State
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	return st, err
}
func validID(id string) bool {
	return id != "" && filepath.Base(id) == id && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}
func (a *Adapter) Discover(ps []proc.Proc) []core.Session {
	var out []core.Session
	for _, p := range ps {
		id := a.SessionID(p)
		if id == "" {
			continue
		}
		st, err := a.Read(id)
		if err != nil || st.PID != p.PID {
			continue
		}
		out = append(out, core.Session{Harness: Name, ID: id, PID: p.PID, TTY: p.TTY, Cwd: st.Cwd, Status: st.Status, Since: st.Updated, WaitingFor: st.Error, Facts: st.Facts, Profile: "default"})
	}
	return out
}
func (a *Adapter) Resume(id string) []string {
	self, _ := os.Executable()
	return []string{self, "control", Name, "--binary", a.Bin, "--state-dir", a.Dir, "--session", id, "--resume"}
}
func (a *Adapter) ParsePrompt(string) (core.Prompt, bool) { return core.Prompt{}, false }
func (a *Adapter) Composer(s string) (string, bool) {
	return "", strings.HasSuffix(strings.TrimSpace(s), "ym agy>")
}
func (a *Adapter) SessionCwd(id string) string { st, _ := a.Read(id); return st.Cwd }
func (a *Adapter) Conversation(id string) (string, error) {
	st, err := a.Read(id)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if st.Conversation == "" {
		return "", fmt.Errorf("Antigravity native conversation identity is not confirmed")
	}
	return filepath.Join(a.Dir, id+".json"), nil
}
func (a *Adapter) Transcript(id string) string {
	if !validID(id) {
		return ""
	}
	return filepath.Join(a.Dir, id+".jsonl")
}

type Request struct {
	Session string `json:"session"`
	Text    string `json:"text"`
	Owner   bool   `json:"owner"`
}
type Receipt struct {
	Accepted  bool   `json:"accepted"`
	Uncertain bool   `json:"uncertain,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (a *Adapter) Message(s core.Session, text string, owner bool) error {
	st, err := a.Read(s.ID)
	if err != nil {
		return err
	}
	if st.PID != s.PID || st.Socket == "" {
		return fmt.Errorf("Antigravity session process changed")
	}
	conn, err := net.DialTimeout("unix", st.Socket, 2*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if err = json.NewEncoder(conn).Encode(Request{Session: s.ID, Text: text, Owner: owner}); err != nil {
		return fmt.Errorf("%w: %v", core.ErrSubmissionUncertain, err)
	}
	var receipt Receipt
	if err = json.NewDecoder(conn).Decode(&receipt); err != nil {
		return fmt.Errorf("%w: %v", core.ErrSubmissionUncertain, err)
	}
	if receipt.Uncertain {
		return fmt.Errorf("%w: %s", core.ErrSubmissionUncertain, receipt.Error)
	}
	if !receipt.Accepted {
		return fmt.Errorf("Antigravity rejected submission: %s", receipt.Error)
	}
	return nil
}
