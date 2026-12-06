package codex

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestPublicReplyExcludesPrivateChannelsAndRecipients(t *testing.T) {
	for _, tc := range []struct {
		channel, recipient string
		public             bool
	}{
		{"", "", true}, {"final", "all", true}, {"commentary", "", true},
		{"analysis", "", false}, {"summary", "", false}, {"final", "agent", false},
	} {
		t.Run(tc.channel+"/"+tc.recipient, func(t *testing.T) {
			raw := json.RawMessage(fmt.Sprintf(`{"type":"message","role":"assistant","channel":%q,"recipient":%q,"content":[{"type":"output_text","text":"done"}]}`, tc.channel, tc.recipient))
			var s scan
			s.add(rolloutLine{Type: "response_item", Timestamp: time.Now(), Payload: raw}, "/repo")
			if (s.Facts.PublicReply != "") == tc.public && (s.Facts.Result != "") == tc.public {
				return
			}
			t.Fatalf("facts=%+v", s.Facts)
		})
	}
}
