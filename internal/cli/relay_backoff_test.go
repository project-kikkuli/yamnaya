package cli

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestADarkHostWaitsLongerForEachFailedRoundTripAndAnAnswerMakesItDueAgain(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	dark := fmt.Errorf("no answer in 1m20s: %w", core.ErrUnreachable)
	for _, c := range []struct {
		name    string
		results []error
		after   time.Duration
		due     bool
	}{
		{"never tried", nil, 0, true},
		{"refused by ym there, not unreachable", []error{errors.New("ym relay sync: database is locked")}, 0, true},
		{"one failure, inside the first wait", []error{dark}, relayRetry - time.Second, false},
		{"one failure, past the first wait", []error{dark}, relayRetry, true},
		{"three failures, inside the doubled wait", []error{dark, dark, dark}, 4*relayRetry - time.Second, false},
		{"three failures, past the doubled wait", []error{dark, dark, dark}, 4 * relayRetry, true},
		{"many failures wait at most the cap", slices.Repeat([]error{dark}, 40), relayRetryMax, true},
		{"many failures, just inside the cap", slices.Repeat([]error{dark}, 40), relayRetryMax - time.Second, false},
		{"an answer after failures", []error{dark, dark, nil}, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &hostBackoff{fails: map[string]int{}, next: map[string]time.Time{}}
			for _, err := range c.results {
				b.note("vm", err, now)
			}
			got := b.due([]string{"vm", "up"}, now.Add(c.after))
			if want := slices.Contains(got, "vm"); want != c.due {
				t.Fatalf("due %q, want vm due %v", got, c.due)
			}
			if !slices.Contains(got, "up") {
				t.Fatalf("due %q: a host that never failed is always due", got)
			}
		})
	}
}
