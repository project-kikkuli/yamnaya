package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

type pushed struct{ path, title, priority, click, body string }

func pushServer(t *testing.T, status int) (*httptest.Server, *[]pushed) {
	var got []pushed
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, pushed{r.URL.Path, r.Header.Get("Title"), r.Header.Get("Priority"), r.Header.Get("Click"), string(b)})
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func runYM(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

func TestOwnerNotificationsReachThePushTopicWithTheirUrgencyAndLink(t *testing.T) {
	for _, c := range []struct {
		name, title, click string
		want               pushed
	}{
		{"done", "ym: g1 done", "", pushed{"/topic", "ym: g1 done", "", "", "fix login: shipped"}},
		{"stuck links the board", "ym: box g2 stuck", "https://board.example/ym/", pushed{"/topic", "ym: box g2 stuck", "high", "https://board.example/ym/", "fix login: shipped"}},
		{"non-ascii title", "ym: g3 done ✓", "", pushed{"/topic", "=?utf-8?q?ym:_g3_done_=E2=9C=93?=", "", "", "fix login: shipped"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv, got := pushServer(t, http.StatusOK)
			st, err := core.OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.SetNotifyTargets(core.NotifyTargets{Push: srv.URL + "/topic", Click: c.click}); err != nil {
				t.Fatal(err)
			}
			if err := ownerNotify(st, nil)(c.title, "fix login: shipped"); err != nil {
				t.Fatal(err)
			}
			if len(*got) != 1 || (*got)[0] != c.want {
				t.Fatalf("pushed %+v, want once %+v", *got, c.want)
			}
		})
	}
}

func TestNotifyTestProvesEachTargetOrSaysWhyNot(t *testing.T) {
	hostDesktop = nil
	for _, c := range []struct {
		name    string
		status  int
		command string
		want    []string
		fails   bool
	}{
		{"push answers", http.StatusOK, "", []string{"push: 200 OK"}, false},
		{"push refused", http.StatusForbidden, "", []string{"push: failed:", "403 Forbidden"}, true},
		{"push and command", http.StatusOK, `test "$YM_NOTIFY_TITLE" = "ym: test"`, []string{"push: 200 OK", "command: ran"}, false},
		{"nothing set", 0, "", []string{}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("YAMNAYA_STATE_DIR", t.TempDir())
			srv, got := pushServer(t, c.status)
			if c.status != 0 {
				if _, err := runYM(t, "notify", "push", srv.URL+"/ym-topic"); err != nil {
					t.Fatal(err)
				}
			}
			if c.command != "" {
				if _, err := runYM(t, "notify", "command", c.command); err != nil {
					t.Fatal(err)
				}
			}
			out, err := runYM(t, "notify", "test")
			if (err != nil) != c.fails {
				t.Fatalf("notify test: %v, want failure %v\n%s", err, c.fails, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("notify test said %q, want %q", out, w)
				}
			}
			if c.status != 0 && (len(*got) != 1 || (*got)[0].title != "ym: test") {
				t.Errorf("pushed %+v, want one test push", *got)
			}
		})
	}
}

func TestNotifyPushOffSendsNothing(t *testing.T) {
	hostDesktop = nil
	t.Setenv("YAMNAYA_STATE_DIR", t.TempDir())
	srv, got := pushServer(t, http.StatusOK)
	for _, args := range [][]string{{"notify", "push", srv.URL + "/t", "--click", "https://board.example/"}, {"notify", "push", "off"}} {
		if _, err := runYM(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	out, _ := runYM(t, "notify")
	if !strings.Contains(out, "push: off") {
		t.Errorf("ym notify said %q, want push off", out)
	}
	if _, err := runYM(t, "notify", "test"); err == nil || len(*got) != 0 {
		t.Errorf("notify test with push off: %v, pushed %+v", err, *got)
	}
}
