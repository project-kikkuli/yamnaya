package cli

import (
	"fmt"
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
	for _, w := range []string{"Not observed on ym's latest board", "board as of 1m ago"} {
		if !strings.Contains(string(raw), w) {
			t.Errorf("off-board page lacks %q", w)
		}
	}
}

func TestAutomaticBriefRetainsDatedResultsAndDirectionWithoutAnAuthoredBrief(t *testing.T) {
	dir := t.TempDir()
	st, err := core.OpenStore(filepath.Join(dir, "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &core.Core{Store: st, StateDir: dir, Procs: func() ([]proc.Proc, error) { return nil, nil }}
	g, m, err := c.NewGoal("import the approved customer data", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SteerContext(core.Board{}, m.ID, "Keep the existing import format because downstream billing depends on it.", core.Owner); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	node := core.Node{Manager: m, Goal: &g, Standing: core.StandMoving}
	// A newer completed subagent follows older sessions in the board's worker order.
	for i := 0; i < 6; i++ {
		node.Workers = append(node.Workers, core.Worker{Name: fmt.Sprintf("completed-%d", i), State: "done", At: now.Add(-time.Duration(20-i) * time.Minute), Activity: fmt.Sprintf("outcome-%d", i)})
	}
	node.Workers = append(node.Workers, core.Worker{Name: "validator", State: "done", At: now.Add(-2 * time.Minute), Member: &core.Member{Facts: core.Facts{
		Doing: core.Action{Tool: "Bash", Detail: "check-import", At: now.Add(-4 * time.Minute)}, Result: "approved rows match\nextra detail", ResultAt: now.Add(-2 * time.Minute),
	}}})
	site := &briefSite{core: c}
	srv := httptest.NewServer(site)
	defer srv.Close()
	for _, elapsed := range []time.Duration{0, 10 * time.Minute} {
		site.observe(core.Board{At: now.Add(elapsed), Tree: []core.Node{node}})
		res, err := http.Get(srv.URL + "/b/" + g.ID)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("GET = %d, %v", res.StatusCode, err)
		}
		body := string(raw)
		for _, want := range []string{"Goal", g.Ask, "Current direction", "because downstream billing depends on it", "No brief recorded yet.", "validator", "outcome-2", "outcome-5", fmt.Sprintf("check-import, %dm ago", 4+int(elapsed.Minutes())), fmt.Sprintf("Last result, %dm ago: approved rows match", 2+int(elapsed.Minutes()))} {
			if !strings.Contains(body, want) {
				t.Errorf("elapsed %s: page lacks %q", elapsed, want)
			}
		}
		for _, absent := range []string{"outcome-0", "outcome-1", "extra detail"} {
			if strings.Contains(body, absent) {
				t.Errorf("elapsed %s: page includes %q", elapsed, absent)
			}
		}
		if strings.Index(body, "Current direction") > strings.Index(body, "validator") {
			t.Error("purpose follows work instead of explaining it")
		}
	}
}
