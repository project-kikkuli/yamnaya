package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func AgyDefault() Profile {
	home, _ := os.UserHomeDir()
	return Profile{Host: LocalHost(), Harness: "agy", ID: "default", Label: "Antigravity native host login", Root: filepath.Join(home, ".gemini", "antigravity-cli")}
}
func validateAgySubscription(p Profile) error {
	if p.ID != "default" || p.Root != AgyDefault().Root {
		return fmt.Errorf("antigravity uses its native host login; isolated profile roots are not supported")
	}
	for _, key := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "AGY_ADC_AUTH", "GOOGLE_APPLICATION_CREDENTIALS", "AGY_LLM_GATEWAY_API_KEY", "AGY_LLM_GATEWAY_URL"} {
		if os.Getenv(key) != "" {
			return fmt.Errorf("antigravity subscription launch refuses %s", key)
		}
	}
	raw, err := os.ReadFile(filepath.Join(p.Root, "settings.json"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var settings struct {
		Provider string `json:"modelProvider"`
		Auth     struct {
			Type string `json:"type"`
		} `json:"auth"`
	}
	if err = json.Unmarshal(raw, &settings); err != nil {
		return fmt.Errorf("read Antigravity subscription settings: %w", err)
	}
	if settings.Provider != "" || settings.Auth.Type != "" && settings.Auth.Type != "oauth-personal" {
		return fmt.Errorf("antigravity settings select a provider outside the personal subscription")
	}
	return nil
}
