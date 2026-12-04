package core

import (
	"errors"
	"strings"
	"testing"
)

func TestAnApprovedRunRunsExactlyItsBlockOnTheOwnersHostAndAnswersTheFiler(t *testing.T) {
	f := newFleet(t)
	g, m := f.b.goal(t, "allergies canary", "/repo/app")
	block := "echo canary > /tmp/canary-nonce"
	it, err := f.b.core.AddItem(Item{Session: m.Session, Kind: KindChore, Question: "Run the canary prod writes", DoLine: "run the canary", RunOn: OwnerRef, RunBlock: block})
	if err != nil {
		t.Fatal(err)
	}
	if it.Recipient != Owner {
		t.Fatalf("a run went to %q; only the owner approves one", it.Recipient)
	}
	n := Need{Item: &it}
	if n.Accept() != CheckRun || n.Check() != CheckNone {
		t.Fatalf("the row's accept is %v and check %v; want approve-and-run on accept only", n.Accept(), n.Check())
	}
	if _, _, err := f.b.core.ApproveRun(it.Key()); err != nil {
		t.Fatal(err)
	}
	syncWork(t, f)
	if len(f.a.launches.starts) != 1 || !strings.Contains(f.a.launches.starts[0].Prompt, block) {
		t.Fatalf("the owner's host started %+v; want one worker running the block", f.a.launches.starts)
	}
	approved, _ := f.b.core.Store.Item(it.Key())
	if approved.Runnable() || approved.State != ItemOpen {
		t.Fatalf("after approval the item is %s, runnable %v", approved.State, approved.Runnable())
	}
	assignments, err := f.b.core.Store.Assignments(g.ID)
	if err != nil || len(assignments) != 1 {
		t.Fatalf("assignments %+v %v", assignments, err)
	}
	if _, err := f.a.core.ReportAssignment(f.a.launches.starts[0].Session, assignments[0].ID, "exit 0; wrote canary"); err != nil {
		t.Fatal(err)
	}
	syncWork(t, f)
	got, err := f.b.core.Inbox(m.Session)
	if err != nil || len(got) != 1 || got[0].State != ItemAnswered || !strings.Contains(got[0].Answer, "exit 0; wrote canary") {
		t.Fatalf("the filer's inbox holds %+v %v; want the run's outcome as the answer", got, err)
	}

	rejected, err := f.b.core.AddItem(Item{Session: m.Session, Kind: KindChore, Question: "Run the second canary", DoLine: "run it", RunOn: OwnerRef, RunScript: "~/canary.sh"})
	if err != nil {
		t.Fatal(err)
	}
	back, _, err := f.b.core.Dismiss(f.b.board(t), rejected.Key(), "not before the freeze lifts")
	if err != nil {
		t.Fatal(err)
	}
	if back.State != ItemDismissed || back.Reason != "not before the freeze lifts" || back.Session != m.Session {
		t.Fatalf("the rejection left %+v; want it dismissed back to the filer with its reason", back)
	}
	if len(f.a.launches.starts) != 1 {
		t.Fatalf("a rejected run started a worker")
	}
}

func TestAChoreAskingTheOwnerToRunCommandsMustCarryThem(t *testing.T) {
	for _, tc := range []struct {
		name string
		it   Item
		ok   bool
	}{
		{"run on your laptop", Item{Question: "Run the allergies canary prod writes on your laptop: block at ~/tmp/canary-run.md"}, false},
		{"run on the owner host", Item{Question: "Execute the backfill from the owner's host"}, false},
		{"with a block", Item{Question: "Run the canary prod writes on your laptop", RunOn: OwnerRef, RunBlock: "./canary --prod"}, true},
		{"with a script", Item{Question: "Run the canary prod writes", RunOn: OwnerRef, RunScript: "~/canary.sh"}, true},
		{"browser login", Item{Question: "Log in to the payer portal in your browser on your laptop"}, true},
		{"no payload", Item{Question: "Run the canary", RunOn: OwnerRef}, false},
		{"both payloads", Item{Question: "Run the canary", RunOn: OwnerRef, RunBlock: "x", RunScript: "y"}, false},
		{"payload without run-on", Item{Question: "Run the canary", RunBlock: "x"}, false},
		{"a decision", Item{Kind: KindDecision, Question: "Run it?", RunOn: OwnerRef, RunBlock: "x", Rec: "yes", Options: []Option{{"a", "b"}, {"c", "d"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "canary", "/repo/app")
			it := tc.it
			it.Session, it.DoLine = m.Session, "run the canary"
			if it.Kind == "" {
				it.Kind = KindChore
			}
			_, err := w.core.AddItem(it)
			if (err == nil) != tc.ok {
				t.Fatalf("filing %+v: %v; want accepted %v", tc.it, err, tc.ok)
			}
			if tc.name == "run on your laptop" && !errors.Is(err, ErrNotReady) {
				t.Fatalf("refusal %v does not say the ask is not ready", err)
			}
		})
	}
}
