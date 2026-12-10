package profile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgyOnlyUsesNativeSubscriptionLogin(t *testing.T) {
	for _, tc := range []struct {
		name, settings, key, value string
		allowed                    bool
	}{
		{name: "native", settings: `{}`, allowed: true},
		{name: "personal", settings: `{"auth":{"type":"oauth-personal"}}`, allowed: true},
		{name: "API provider", settings: `{"modelProvider":"gemini"}`},
		{name: "business billing", settings: `{"auth":{"type":"oauth-business"}}`},
		{name: "API key", settings: `{}`, key: "GEMINI_API_KEY", value: "test"},
		{name: "ADC", settings: `{}`, key: "AGY_ADC_AUTH", value: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			p := AgyDefault()
			if err := os.MkdirAll(p.Root, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p.Root, "settings.json"), []byte(tc.settings), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.key != "" {
				t.Setenv(tc.key, tc.value)
			}
			if err := p.ValidateSubscription(""); (err == nil) != tc.allowed {
				t.Fatalf("allowed=%v: %v", tc.allowed, err)
			}
		})
	}
}
