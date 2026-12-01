package cli

import (
	"strings"
	"testing"
)

func TestABareWordIsRefusedAsAMistypedSubcommandWhileAnAskStarts(t *testing.T) {
	t.Setenv("YAMNAYA_NO_SERVE", "1")
	for _, tc := range []struct {
		args    []string
		refused bool
	}{
		{[]string{"context-cap"}, true},
		{[]string{"bogus"}, true},
		{[]string{"make", "it", "stream"}, true},
		{[]string{"make the export endpoint stream"}, false},
		{[]string{"--", "deploy"}, false},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			c := relayHost(t, t.TempDir())
			_, err := goalRun(c, "", append([]string{"--repo", t.TempDir()}, tc.args...)...)
			if refused := err != nil && strings.Contains(err.Error(), "has no subcommand"); refused != tc.refused {
				t.Fatalf("ym goal %q: err %v, want refused %t", tc.args, err, tc.refused)
			}
			o, err := c.LoadOrg()
			if err != nil {
				t.Fatal(err)
			}
			if tc.refused == (len(o.Goals) != 0) {
				t.Fatalf("ym goal %q recorded %d goals", tc.args, len(o.Goals))
			}
		})
	}
}
