package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

func TestABriefPageLeadsWithLiveFactsAndSaysHowOldItsBriefIs(t *testing.T) {
	dir := t.TempDir()
	st, err := core.OpenStore(filepath.Join(dir, "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &core.Core{Store: st, StateDir: dir, Procs: func() ([]proc.Proc, error) { return nil, nil }}
	g, m, err := c.NewGoal("ship the importer", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	chief, err := c.NewChief("data", "", dir, "", []string{m.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.Session = "manager-session"
	if err := st.SaveManager(m); err != nil {
		t.Fatal(err)
	}
	if _, err := c.WriteBrief("manager-session", core.Brief{Assessment: "parser drafted", Changed: "x", Uncertainty: "none", Next: "merge", WaitingOn: "CI"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	agent := core.Live{Session: core.Session{ID: "agent-session", Status: core.Busy, Since: now,
		Facts: core.Facts{Doing: core.Action{Tool: "Edit", Detail: "parser.go", At: now}, Result: "parser handles quoted fields", Context: 61_000,
			PRs: []core.PR{{URL: "https://github.com/o/r/pull/12", Repo: "o/r", Number: 12, Status: &core.PRStatus{State: "OPEN", Failed: 1, Passed: 3}}}}}}
	goal := core.Node{Manager: m, Goal: &g, Standing: core.StandMoving,
		Live: &core.Live{Session: core.Session{ID: "manager-session", Status: core.Waiting,
			Facts: core.Facts{Doing: core.Action{Tool: "Bash", Detail: "ym wait", At: now}, Result: "waiting on CI for #12", Context: 84_000}}},
		Agents:  []core.Live{agent},
		Workers: []core.Worker{{Session: agent.Key(), Name: "parser agent", State: "busy", PRs: agent.PRs}},
		Feed: core.Feed{Recent: []core.GoalEvent{
			{Kind: core.EventCIRed, Payload: "ci red on o/r#12", Created: now.Add(time.Minute)},
			{Kind: core.EventPROpened, Payload: "opened o/r#12", Created: now.Add(time.Minute)},
		}}}
	site := &briefSite{core: c}
	site.observe(core.Board{At: now.Add(-12 * time.Second), Tree: []core.Node{{Manager: chief, Standing: core.StandMoving, Children: []core.Node{goal}}}})
	srv := httptest.NewServer(site)
	defer srv.Close()
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/b/" + g.ID, []string{"Live now", "As of 12s ago", "waiting on CI for #12", "84k context", "parser agent", "Edit: parser.go", "61k context",
			"o/r#12", "ci failing 3/4", "ci red on o/r#12", "Manager's brief", "written just now, 2 events since", "parser drafted"}},
		{"/b/" + chief.ID, []string{"Live now", "As of 12s ago", "parser agent", "Edit: parser.go", "ci red on o/r#12"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			res, err := http.Get(srv.URL + tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			raw, _ := io.ReadAll(res.Body)
			body := string(raw)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET = %d: %s", res.StatusCode, body)
			}
			for _, w := range tc.want {
				if !strings.Contains(body, w) {
					t.Errorf("page lacks %q", w)
				}
			}
			if strings.Contains(body, "stale") {
				t.Errorf("page calls the brief stale")
			}
			if live, brief := strings.Index(body, "Live now"), strings.Index(body, "parser drafted"); tc.path == "/b/"+g.ID && live > brief {
				t.Errorf("live facts come after the brief")
			}
		})
	}
	m.LastError = "queued for machine capacity: memory pressure level 2, swap 1.5 GiB"
	site.observe(core.Board{At: now, Tree: []core.Node{{Manager: m, Goal: &g, Standing: core.StandDown}}})
	res, err := http.Get(srv.URL + "/b/" + g.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(raw), m.LastError) {
		t.Errorf("a queued manager's page does not say why it has not started")
	}
	site.observe(core.Board{At: time.Now().Add(-90 * time.Second)})
	res, err = http.Get(srv.URL + "/b/" + g.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ = io.ReadAll(res.Body)
	for _, w := range []string{"Not on ym's board right now (ended or not started)", "board as of 1m ago"} {
		if !strings.Contains(string(raw), w) {
			t.Errorf("off-board page lacks %q", w)
		}
	}
}
