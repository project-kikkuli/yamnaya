package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// batchSource reads pull requests in batches and counts every request, as GitHub meters them.
type batchSource struct {
	mu            sync.Mutex
	batches, ones int
	now           func() time.Time
	unreadable    map[string]bool
	down          bool
	// poison fails every batch that asks for it, as a URL GitHub rejects fails the whole query.
	poison string
}

func (s *batchSource) PRStatuses(urls []string) (map[string]PRStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batches++
	if s.down {
		return nil, errors.New("GraphQL budget exhausted")
	}
	for _, u := range urls {
		if u == s.poison {
			return nil, errors.New("variable provided invalid value")
		}
	}
	out := map[string]PRStatus{}
	for _, u := range urls {
		if !s.unreadable[u] {
			out[u] = PRStatus{State: "OPEN", Passed: 1, Fetched: s.now()}
		}
	}
	return out, nil
}

func (s *batchSource) PRStatus(url string) (PRStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ones++
	return PRStatus{State: "OPEN", Fetched: s.now()}, nil
}

// TestOpenPullRequestsStayFreshWithinGitHubsBudget runs four minutes of ym serve's five-second cycle over a board of open pull
// requests and counts the requests it makes: every one stays fresh, in batches, with only what a batch could not read asked alone.
func TestOpenPullRequestsStayFreshWithinGitHubsBudget(t *testing.T) {
	for _, c := range []struct {
		prs, unreadable int
	}{{10, 0}, {1000, 0}, {1000, 3}} {
		t.Run(fmt.Sprintf("%d open, %d unreadable", c.prs, c.unreadable), func(t *testing.T) {
			st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
			src := &batchSource{now: func() time.Time { return now }, unreadable: map[string]bool{}}
			c2 := &Core{Store: st, PRs: src, Now: func() time.Time { return now }}
			var b Board
			for i := range c.prs {
				url := fmt.Sprintf("https://github.com/acme/app/pull/%d", i+1)
				if i < c.unreadable {
					src.unreadable[url] = true
				}
				b.Sessions = append(b.Sessions, Live{Session: Session{ID: fmt.Sprint(i), Facts: Facts{PRs: []PR{{URL: url}}}}})
			}
			cycles := int(4 * time.Minute / (5 * time.Second))
			for range cycles {
				if _, err := c2.RefreshPRs(b); err != nil {
					t.Fatal(err)
				}
				known, err := st.PRStatuses()
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range b.Sessions {
					if got := known[s.PRs[0].URL]; now.Sub(got.Fetched) >= PRStale {
						t.Fatalf("%s last read %v ago", s.PRs[0].URL, now.Sub(got.Fetched))
					}
				}
				now = now.Add(5 * time.Second)
			}
			// Each pull request is read once per PRStale; a cycle's due ones share batches.
			reads := c.prs * int(4*time.Minute/PRStale)
			if most := cycles + reads/PRBatchSize; src.batches > most {
				t.Errorf("%d batch requests in four minutes, want at most %d", src.batches, most)
			}
			if most := c.unreadable * (int(4*time.Minute/PRStale) + 1); src.ones > most {
				t.Errorf("%d single requests in four minutes, want at most %d", src.ones, most)
			}
		})
	}
}

// TestAFailingBatchNeverFansOutIntoSingleRequests keeps a GitHub outage or an exhausted budget from costing one request per pull
// request: the cycle stops at the first failed batch and every pull request stays due.
func TestAFailingBatchNeverFansOutIntoSingleRequests(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	src := &batchSource{now: func() time.Time { return now }, down: true}
	c := &Core{Store: st, PRs: src, Now: func() time.Time { return now }}
	var b Board
	for i := range 500 {
		b.Sessions = append(b.Sessions, Live{Session: Session{ID: fmt.Sprint(i), Facts: Facts{PRs: []PR{{URL: fmt.Sprintf("https://github.com/acme/app/pull/%d", i+1)}}}}})
	}
	if _, err := c.RefreshPRs(b); err == nil || src.batches != 3 || src.ones != 0 {
		t.Fatalf("err %v, %d batches and %d single requests, want the failure, the batch and its two halves, and none", err, src.batches, src.ones)
	}
	if known, _ := st.PRStatuses(); len(known) != 0 {
		t.Fatalf("an outage recorded %d pull requests; every one must stay due", len(known))
	}
}

// TestOnePullRequestThatFailsEveryBatchStarvesNoOther keeps one URL GitHub rejects from failing every batch it is in, cycle after
// cycle: it is found by halving and recorded unread, and every other pull request is read.
func TestOnePullRequestThatFailsEveryBatchStarvesNoOther(t *testing.T) {
	for _, at := range []int{0, 37, 119} {
		t.Run(fmt.Sprintf("poison at %d", at), func(t *testing.T) {
			st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
			src := &batchSource{now: func() time.Time { return now }, poison: fmt.Sprintf("https://github.com/acme/app/pull/%d", at+1)}
			c := &Core{Store: st, PRs: src, Now: func() time.Time { return now }}
			var b Board
			for i := range 120 {
				b.Sessions = append(b.Sessions, Live{Session: Session{ID: fmt.Sprint(i), Facts: Facts{PRs: []PR{{URL: fmt.Sprintf("https://github.com/acme/app/pull/%d", i+1)}}}}})
			}
			if _, err := c.RefreshPRs(b); err != nil {
				t.Fatal(err)
			}
			known, err := st.PRStatuses()
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range b.Sessions {
				url := s.PRs[0].URL
				want := "OPEN"
				if url == src.poison {
					want = "UNKNOWN"
				}
				if got := known[url].State; got != want {
					t.Fatalf("%s is %q, want %q", url, got, want)
				}
			}
			if src.ones != 0 {
				t.Fatalf("%d single requests, want none", src.ones)
			}
		})
	}
}

// budgetSource is a batchSource that reports a fixed share of the account's budget left and counts reads per pull request.
type budgetSource struct {
	batchSource
	left  float64
	reset time.Time
	reads map[string]int
}

func (s *budgetSource) Budget() (float64, time.Time, bool) { return s.left, s.reset, true }

func (s *budgetSource) PRStatuses(urls []string) (map[string]PRStatus, error) {
	for _, u := range urls {
		s.reads[u]++
	}
	return s.batchSource.PRStatuses(urls)
}

// TestReadsSlowAsTheBudgetFallsAndGoalsKeepTheirsLongest runs an hour of ym serve's cycle at a fixed share of the account's
// budget left: full pace above half, slower and slower below it, the board's other pull requests at the slowest pace from a
// quarter, and every read stopping at a tenth.
func TestReadsSlowAsTheBudgetFallsAndGoalsKeepTheirsLongest(t *testing.T) {
	for _, c := range []struct {
		left               float64
		goalMin, goalMax   int
		boardMin, boardMax int
	}{
		{0.9, 29, 31, 29, 31},
		{0.5, 29, 31, 29, 31},
		{0.3, 3, 5, 3, 5},
		{0.2, 2, 4, 2, 3},
		{0.05, 0, 0, 0, 0},
	} {
		t.Run(fmt.Sprintf("%.0f%% left", c.left*100), func(t *testing.T) {
			st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
			src := &budgetSource{batchSource: batchSource{now: func() time.Time { return now }}, left: c.left, reset: now.Add(2 * time.Hour), reads: map[string]int{}}
			core := &Core{Store: st, PRs: src, Now: func() time.Time { return now }}
			b := Board{Org: Org{Managers: map[string]Manager{"m1": {ID: "m1"}}, Goals: map[string]Goal{}, Sessions: map[string]string{"goal-agent": "m1"}}}
			for i := range 2 {
				var prs []PR
				for j := range 5 {
					prs = append(prs, PR{URL: fmt.Sprintf("https://github.com/acme/app/pull/%d", i*10+j)})
				}
				b.Sessions = append(b.Sessions, Live{Session: Session{ID: []string{"goal-agent", "own"}[i], Facts: Facts{PRs: prs}}})
			}
			for _, pr := range b.Sessions[0].PRs {
				st.SavePRStatus(pr.URL, PRStatus{State: "OPEN", Fetched: now.Add(-time.Hour)})
			}
			for _, pr := range b.Sessions[1].PRs {
				st.SavePRStatus(pr.URL, PRStatus{State: "OPEN", Fetched: now.Add(-time.Hour)})
			}
			for range int(time.Hour / (5 * time.Second)) {
				if _, err := core.RefreshPRs(b); err != nil {
					t.Fatal(err)
				}
				now = now.Add(5 * time.Second)
			}
			for i, want := range [][2]int{{c.goalMin, c.goalMax}, {c.boardMin, c.boardMax}} {
				for _, pr := range b.Sessions[i].PRs {
					if got := src.reads[pr.URL]; got < want[0] || got > want[1] {
						t.Errorf("%s read %d times in the hour, want %d to %d", pr.URL, got, want[0], want[1])
					}
				}
			}
		})
	}
}

func TestPullRequestsTheOwnerWroteStayFreshWithNoSessionOnTheBoard(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	src := &batchSource{now: func() time.Time { return now }, unreadable: map[string]bool{}}
	c := &Core{Store: st, PRs: src, Now: func() time.Time { return now }}
	url := "https://github.com/acme/august/pull/3"
	if err := st.SyncAuthored(map[string]string{url: "Ship it"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := c.RefreshPRs(Board{}); err != nil {
			t.Fatal(err)
		}
		got, _ := st.PRStatuses()
		if got[url].Fetched != now {
			t.Fatalf("status fetched %v, want %v", got[url].Fetched, now)
		}
		now = now.Add(PRStale)
	}
}

// mergeSource answers each read with the next merge state GitHub reports, for head h1 unless a state names another head.
type mergeSource struct {
	now   func() time.Time
	reads []PRMergeFacts
}

func (s *mergeSource) PRStatuses(urls []string) (map[string]PRStatus, error) {
	out := map[string]PRStatus{}
	for _, u := range urls {
		m := s.reads[0]
		s.reads = s.reads[1:]
		m.Author, m.Viewer = "mira", "mira"
		if m.OID == "" {
			m.OID = "h1"
		}
		out[u] = PRStatus{State: "OPEN", Passed: 1, Fetched: s.now(), Merge: m}
	}
	return out, nil
}

func (s *mergeSource) PRStatus(string) (PRStatus, error) { return PRStatus{}, errors.New("unused") }

func TestAPullRequestKeepsItsMergeStateWhileGitHubRecomputesIt(t *testing.T) {
	clean := PRMergeFacts{Mergeable: "MERGEABLE", MergeState: "CLEAN"}
	unknown := PRMergeFacts{Mergeable: "UNKNOWN", MergeState: "UNKNOWN"}
	for _, tc := range []struct {
		name  string
		reads []PRMergeFacts
		ready bool
	}{
		{"clean then unknown", []PRMergeFacts{clean, unknown}, true},
		{"unknown from the start", []PRMergeFacts{unknown, unknown}, false},
		{"clean then conflicting", []PRMergeFacts{clean, {Mergeable: "CONFLICTING", MergeState: "DIRTY"}}, false},
		{"clean then unknown on a new head", []PRMergeFacts{clean, {OID: "h2", Mergeable: "UNKNOWN", MergeState: "UNKNOWN"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
			c := &Core{Store: st, PRs: &mergeSource{now: func() time.Time { return now }, reads: tc.reads}, Now: func() time.Time { return now }}
			url := "https://github.com/acme/august/pull/3"
			if err := st.SyncAuthored(map[string]string{url: "Ship it"}); err != nil {
				t.Fatal(err)
			}
			for range tc.reads {
				if _, err := c.RefreshPRs(Board{}); err != nil {
					t.Fatal(err)
				}
				now = now.Add(PRStale)
			}
			got, _ := st.PRStatuses()
			if got[url].ReadyToMerge(now) != tc.ready {
				t.Fatalf("after %d reads %+v ready %v, want %v", len(tc.reads), got[url].Merge, got[url].ReadyToMerge(now), tc.ready)
			}
		})
	}
}

// settledSource answers every read with the same pull request, GitHub still computing its merge state after the first.
type settledSource struct {
	now    func() time.Time
	reads  int
	failed int
}

func (s *settledSource) PRStatuses(urls []string) (map[string]PRStatus, error) {
	s.reads++
	m := PRMergeFacts{Author: "mira", Viewer: "mira", OID: "h1", Mergeable: "MERGEABLE", MergeState: "CLEAN"}
	failed := 0
	if s.reads > 1 {
		m.Mergeable, m.MergeState = "UNKNOWN", "UNKNOWN"
		failed = s.failed
	}
	out := map[string]PRStatus{}
	for _, u := range urls {
		out[u] = PRStatus{State: "OPEN", Review: "APPROVED", Passed: 1, Failed: failed, Fetched: s.now(), Merge: m}
	}
	return out, nil
}

func (s *settledSource) PRStatus(string) (PRStatus, error) { return PRStatus{}, errors.New("unused") }

func TestAKeptCleanMergeStateDoesNotHideACheckThatFailsOnTheSameHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed int
		ready  bool
	}{
		{"nothing failed", 0, true},
		{"a check failed", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
			c := &Core{Store: st, PRs: &settledSource{now: func() time.Time { return now }, failed: tc.failed}, Now: func() time.Time { return now }}
			url := "https://github.com/acme/august/pull/3"
			if err := st.SyncAuthored(map[string]string{url: "Ship it"}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if _, err := c.RefreshPRs(Board{}); err != nil {
					t.Fatal(err)
				}
				now = now.Add(PRStale)
			}
			got, _ := st.PRStatuses()
			if got[url].Merge.MergeState != "CLEAN" || got[url].ReadyForOwner(now) != tc.ready {
				t.Fatalf("%+v ready %v, want %v", got[url], got[url].ReadyForOwner(now), tc.ready)
			}
		})
	}
}

func TestAPullRequestNothingNamesIsReadSlowlyUntilItCloses(t *testing.T) {
	st, err := OpenStore(filepath.Join(t.TempDir(), "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	url := "https://github.com/me/app/pull/1"
	if err := st.SavePRStatus(url, PRStatus{State: "OPEN", Fetched: now, Merge: PRMergeFacts{OID: "h1", Mergeable: "MERGEABLE", MergeState: "CLEAN"}}); err != nil {
		t.Fatal(err)
	}
	src := &countingSource{calls: map[string]int{}}
	c := &Core{Store: st, PRs: src, Now: func() time.Time { return now }}
	for _, step := range []struct {
		after time.Duration
		reads int
	}{{PRStale, 0}, {PRSlowest, 1}, {PRSlowest, 1}} {
		now = now.Add(step.after)
		if _, err := c.RefreshPRs(Board{}); err != nil {
			t.Fatal(err)
		}
		if src.calls[url] != step.reads {
			t.Fatalf("read %d times after %v, want %d", src.calls[url], step.after, step.reads)
		}
	}
	got, _ := st.PRStatuses()
	if got[url].State != "MERGED" {
		t.Fatalf("state %s, want the merged state the read found", got[url].State)
	}
}
