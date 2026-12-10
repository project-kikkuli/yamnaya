package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SubscriptionOverrides are the environment variables that make a harness bill something other than its login's subscription.
func SubscriptionOverrides() []string { return slices.Clone(subscriptionOverrides) }

var subscriptionOverrides = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
	"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "CLAUDE_CODE_OAUTH_SCOPES",
	"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_PROJECT_DIR_NAME",
	"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL",
	"CODEX_REFRESH_TOKEN_URL_OVERRIDE", "CODEX_REVOKE_TOKEN_URL_OVERRIDE", "CODEX_APP_SERVER_LOGIN_CLIENT_ID",
}

type claudeSettings struct {
	helper            string
	env               map[string]string
	badHelper, badEnv bool
}

func decodeClaudeSettings(b []byte) (claudeSettings, error) {
	var settings claudeSettings
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		return settings, err
	}
	if raw := doc["apiKeyHelper"]; len(raw) > 0 {
		settings.badHelper = json.Unmarshal(raw, &settings.helper) != nil
	}
	if raw := doc["env"]; len(raw) > 0 {
		settings.badEnv = json.Unmarshal(raw, &settings.env) != nil
	}
	return settings, nil
}

func (p Profile) ValidateSubscription(cwd string) error {
	if p.Harness == "agy" {
		return validateAgySubscription(p)
	}
	if err := p.DefaultConstraint(); err != nil {
		return err
	}
	if p.ID == "default" {
		return nil
	}
	if p.Harness == "codex" {
		config, err := readCodexConfig(p.Root)
		if err != nil {
			return err
		}
		if config.APIKey != "" || config.APIKeyHelper != "" || config.OpenAIBaseURL != "" || config.ChatGPTBaseURL != "" || strings.Contains(config.ForcedLoginMethod, "api") || (config.ModelProvider != "" && config.ModelProvider != "openai") {
			return fmt.Errorf("profile %s config overrides subscription authentication", p.ID)
		}

		return nil
	}
	paths := []string{filepath.Join(p.Root, "settings.json")}
	if cwd != "" {
		paths = append(paths, filepath.Join(cwd, ".claude", "settings.json"), filepath.Join(cwd, ".claude", "settings.local.json"))
	}
	for _, path := range paths {
		settings, err := readDecoded(path, decodeClaudeSettings)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if settings.badHelper {
			return fmt.Errorf("profile %s has an invalid apiKeyHelper setting", p.ID)
		}
		if settings.helper != "" {
			return fmt.Errorf("profile %s uses apiKeyHelper instead of its subscription", p.ID)
		}
		if settings.badEnv {
			return fmt.Errorf("profile %s settings env must contain string values", p.ID)
		}
		{
			for _, k := range subscriptionOverrides {
				if v, ok := settings.env[k]; ok && v != "" {
					return fmt.Errorf("profile %s settings override subscription authentication (%s)", p.ID, k)
				}
			}
			for _, k := range []string{"CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR"} {
				if v, ok := settings.env[k]; ok && v != p.Root {
					return fmt.Errorf("profile %s settings redirect %s", p.ID, k)
				}
			}
		}
	}
	return nil
}

func (p Profile) SubscriptionSafe(cwd string) bool {
	if p.Harness == "agy" {
		return validateAgySubscription(p) == nil
	}
	if p.DefaultConstraint() != nil {
		return false
	}
	if p.AuthOverride {
		return false
	}
	if p.ID == "default" {
		p.ID = "default-validation"
	}
	return p.ValidateSubscription(cwd) == nil
}
func authEnvironment(harness string) bool {
	for _, key := range subscriptionOverrides {
		matches := strings.HasPrefix(key, "ANTHROPIC_") || strings.HasPrefix(key, "CLAUDE_")
		if harness == "codex" {
			matches = strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_")
		}
		// A base URL only routes the login's own requests, through a proxy say; it bills no other account.
		if matches && !strings.HasSuffix(key, "_BASE_URL") && os.Getenv(key) != "" {
			return true
		}
	}
	return false
}

func (p Profile) DefaultConstraint() error {
	if p.Harness == "claude" && ID(p.ID) == "default" && p.RootSet && (p.RootValue == "" || !filepath.IsAbs(p.RootValue)) {
		return fmt.Errorf("default CLAUDE_CONFIG_DIR is empty or relative: installed Claude uses it verbatim, so its storage depends on the working directory; choose a named absolute profile, or intentionally unset CLAUDE_CONFIG_DIR or configure an absolute default")
	}
	return nil
}
