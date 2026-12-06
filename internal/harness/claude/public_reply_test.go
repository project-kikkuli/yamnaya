package claude

import (
	"encoding/json"
	"testing"
)

func TestPublicReplyExcludesSidechains(t *testing.T) {
	for _, side := range []bool{false, true} {
		t.Run(map[bool]string{false: "main", true: "sidechain"}[side], func(t *testing.T) {
			var r record
			if err := json.Unmarshal([]byte(`{"type":"assistant","message":{"id":"m","content":[{"type":"text","text":"done"}]}}`), &r); err != nil {
				t.Fatal(err)
			}
			r.IsSidechain = side
			var s scan
			s.add(r)
			if (s.Facts.PublicReply != "") == side || (s.Facts.Result != "") == side {
				t.Fatalf("facts=%+v", s.Facts)
			}
		})
	}
}
