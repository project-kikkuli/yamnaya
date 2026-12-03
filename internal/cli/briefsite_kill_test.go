package cli

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

func TestWebBulkKillRequiresReviewedOneUseConfirmation(t *testing.T) {
	dir := t.TempDir()
	store, err := core.OpenStore(filepath.Join(dir, "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	c := &core.Core{Store: store, StateDir: dir, Procs: func() ([]proc.Proc, error) { return nil, nil }}
	g, m, err := c.NewGoal("ship importer", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	site := &briefSite{core: c}
	site.observe(core.Board{At: time.Now(), Tree: []core.Node{{Manager: m, Goal: &g, Standing: core.StandMoving}}})
	srv := httptest.NewServer(site)
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	token, _ := site.token()
	post := func(path string, form url.Values) (int, string) {
		t.Helper()
		r, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", srv.URL)
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	code, _ := post("/kill/review", url.Values{"selection": {"node:" + m.ID}})
	if code != 403 {
		t.Fatalf("missing CSRF token=%d", code)
	}
	code, body := post("/kill/review", url.Values{"token": {token}, "selection": {"node:" + m.ID}})
	if code != 200 || !strings.Contains(body, m.Label()) || !strings.Contains(body, "["+m.ID+"]") {
		t.Fatalf("review=%d %s", code, body)
	}
	before, _ := store.Goal(g.ID)
	if before.State != core.GoalActive {
		t.Fatal("preview killed work")
	}
	match := regexp.MustCompile(`name="review" value="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("missing review identity")
	}
	form := url.Values{"token": {token}, "review": {match[1]}}
	code, body = post("/kill/confirm", form)
	if code != 303 {
		t.Fatalf("confirmation=%d %s", code, body)
	}
	after, _ := store.Goal(g.ID)
	if after.State != core.GoalKilled {
		t.Fatalf("state=%s", after.State)
	}
	code, _ = post("/kill/confirm", form)
	if code != 409 {
		t.Fatalf("replayed confirmation=%d", code)
	}
}

func TestKilledWebGroupsKeepActiveReportsVisible(t *testing.T) {
	active, killed := killBriefNodes([]briefNode{{ID: "dead", Standing: core.StandKilled, Reports: []briefNode{{ID: "alive", Standing: core.StandMoving}}}})
	if len(active) != 1 || active[0].ID != "alive" || len(killed) != 1 || len(killed[0].Reports) != 0 {
		t.Fatalf("active=%+v killed=%+v", active, killed)
	}
}

type unsupportedBulkRemote struct{ calls [][]string }

func (r *unsupportedBulkRemote) Hosts() []string                    { return []string{"box"} }
func (r *unsupportedBulkRemote) Boards() []core.RemoteBoard         { return nil }
func (r *unsupportedBulkRemote) Attach(string, ...string) *exec.Cmd { return nil }
func (r *unsupportedBulkRemote) Run(_ string, args ...string) (string, error) {
	r.calls = append(r.calls, args)
	return "", errors.New("unknown command kill-selection")
}

func TestWebRemoteBulkKillRefusesUnsupportedVersionWithoutKilling(t *testing.T) {
	dir := t.TempDir()
	store, err := core.OpenStore(filepath.Join(dir, "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	remote := &unsupportedBulkRemote{}
	c := &core.Core{Store: store, StateDir: dir, Remotes: remote, Procs: func() ([]proc.Proc, error) { return nil, nil }}
	site := &briefSite{core: c}
	site.observe(core.Board{At: time.Now(), Tree: []core.Node{{Manager: core.Manager{ID: "box/mgr1", Host: "box", Name: "remote-task"}, Goal: &core.Goal{ID: "box/goal1", State: core.GoalActive}}}})
	token, _ := site.token()
	srv := httptest.NewServer(site)
	defer srv.Close()
	form := url.Values{"token": {token}, "selection": {"node:box/mgr1"}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/kill/review", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != 409 || !strings.Contains(string(raw), "update") {
		t.Fatalf("response=%d %s", res.StatusCode, raw)
	}
	if len(remote.calls) != 1 || remote.calls[0][0] != "kill-selection" || remote.calls[0][1] != "plan" {
		t.Fatalf("unexpected remote effects: %v", remote.calls)
	}
}

func TestWebChoicesPreserveCollidingHostSessionIdentities(t *testing.T) {
	b := core.Board{Sessions: []core.Live{{Session: core.Session{ID: "same-id"}}, {Session: core.Session{ID: "same-id"}, Remote: "box-a"}, {Session: core.Session{ID: "same-id"}, Remote: "box-b"}}}
	choices := boardKillChoices(b)
	for i, want := range []string{"session:same-id", "session:box-a/same-id", "session:box-b/same-id"} {
		if choices[i].Ref != want {
			t.Fatalf("choices=%+v", choices)
		}
	}
}
