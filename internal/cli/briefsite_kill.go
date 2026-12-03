package cli

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"html/template"
	"net/http"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

type killReview struct {
	Plan    core.KillSelectionPlan
	Created time.Time
}
type killChoice struct{ Ref, Label string }
type killFailureView struct {
	Token, Completed, Failure string
	Choices                   []killChoice
}

type killReviewView struct {
	Token, ID string
	Affected  []string
	Toll      string
}

func (s *briefSite) serveKillSelection(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != "/kill/review" && path != "/kill/confirm" {
		return false
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "post only", http.StatusMethodNotAllowed)
		return true
	}
	token, err := s.token()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return true
	}
	if !s.sameOrigin(r) || subtle.ConstantTimeCompare([]byte(r.PostFormValue("token")), []byte(token)) != 1 {
		http.Error(w, "reload this page before acting", http.StatusForbidden)
		return true
	}
	if path == "/kill/review" {
		b, err := s.latest()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return true
		}
		p, err := s.core.PlanKillSelection(b, r.PostForm["selection"])
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return true
		}
		var bytes [16]byte
		if _, err = rand.Read(bytes[:]); err != nil {
			http.Error(w, err.Error(), 500)
			return true
		}
		id := hex.EncodeToString(bytes[:])
		s.mu.Lock()
		if s.killReviews == nil {
			s.killReviews = map[string]killReview{}
		}
		for key, v := range s.killReviews {
			if time.Since(v.Created) > 10*time.Minute {
				delete(s.killReviews, key)
			}
		}
		s.killReviews[id] = killReview{p, time.Now()}
		s.mu.Unlock()
		s.render(w, killReviewPage, killReviewView{Token: token, ID: id, Affected: p.Affected, Toll: s.core.WeighKillSelection(p).String()})
		return true
	}
	id := r.PostFormValue("review")
	s.mu.Lock()
	review, ok := s.killReviews[id]
	delete(s.killReviews, id)
	s.mu.Unlock()
	if !ok || time.Since(review.Created) > 10*time.Minute {
		http.Error(w, "this confirmation expired or was used; review the selection again", http.StatusConflict)
		return true
	}
	b, err := s.core.Board()
	if err == nil {
		b, err = s.core.WithHostRows(b)
	}
	message := ""
	if err == nil {
		message, err = s.core.ExecuteKillSelection(b, review.Plan)
	}
	if err != nil {
		var choices []killChoice
		if fresh, freshErr := s.core.Board(); freshErr == nil {
			if fresh, freshErr = s.core.WithHostRows(fresh); freshErr == nil {
				for _, ref := range review.Plan.Selections {
					if _, planErr := s.core.PlanKillSelection(fresh, []string{ref}); planErr == nil {
						choices = append(choices, killChoice{Ref: ref, Label: ref})
					}
				}
			}
		}
		w.WriteHeader(http.StatusConflict)
		s.render(w, killFailurePage, killFailureView{Token: token, Completed: message, Failure: err.Error(), Choices: choices})
		return true
	}
	http.Redirect(w, r, s.prefix()+"/", http.StatusSeeOther)
	return true
}

func killBriefNodes(nodes []briefNode) ([]briefNode, []briefNode) {
	var active, killed []briefNode
	for _, n := range nodes {
		children, ended := killBriefNodes(n.Reports)
		n.Reports = children
		killed = append(killed, ended...)
		if n.Standing == core.StandKilled {
			active = append(active, n.Reports...)
			n.Reports = nil
			killed = append(killed, n)
		} else {
			active = append(active, n)
		}
	}
	return active, killed
}

func boardKillChoices(b core.Board) []killChoice {
	var out []killChoice
	for _, v := range b.Sessions {
		out = append(out, killChoice{Ref: "session:" + core.KillSessionKey(v), Label: v.Label() + " [" + core.KillSessionKey(v) + "]"})
	}
	var walk func([]core.Node)
	walk = func(nodes []core.Node) {
		for _, n := range nodes {
			if n.Manager.Host != "" && (n.Goal == nil || !n.Goal.Ended()) {
				out = append(out, killChoice{Ref: "node:" + n.Manager.ID, Label: n.Manager.Label() + " [" + n.Manager.ID + "]"})
			}
			walk(n.Children)
		}
	}
	walk(b.Tree)
	return out
}

var killReviewPage = template.Must(template.New("kill-review").Funcs(siteFuncs).Parse(`<!doctype html><html><head><title>Review selected kill</title>` + siteStyle + `</head><body data-confirmation="true"><h1>Review selected work</h1><p>{{.Toll}}</p><p>The listed sessions stop. A goal includes its manager, workers and verifier. Retiring a chief leaves its reports running.</p><ul>{{range .Affected}}<li>{{.}}</li>{{end}}</ul><form method="post" action="{{at "/kill/confirm"}}"><input type="hidden" name="token" value="{{.Token}}"><input type="hidden" name="review" value="{{.ID}}"><button type="submit">Kill listed work</button> <a href="{{at "/"}}">Cancel</a></form></body></html>`))

var killFailurePage = template.Must(template.New("kill-failure").Funcs(siteFuncs).Parse(`<!doctype html><html><head><title>Selected work remaining</title>` + siteStyle + `</head><body data-confirmation="true"><h1>Some selected work remains</h1>{{if .Completed}}<h2>Completed</h2><p>{{.Completed}}</p>{{end}}<h2>Stopped here</h2><p>{{.Failure}}</p><form method="post" action="{{at "/kill/review"}}"><input type="hidden" name="token" value="{{.Token}}">{{range .Choices}}<p><label><input type="checkbox" name="selection" value="{{.Ref}}" checked> {{.Label}}</label></p>{{end}}<button type="submit">Review remaining selection</button></form><a href="{{at "/"}}">Back to board</a></body></html>`))
