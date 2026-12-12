package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseExampleYAMLConfig(t *testing.T) {
	t.Setenv("VLLM_API_KEY", "sk-test-token")
	t.Setenv("FEISHU_WEBHOOK_URL", "https://open.feishu.cn/open-apis/bot/v2/hook/demo")

	examplePath := filepath.Join("..", "..", "configs", "config.example.yaml")
	cfg, err := Load(examplePath)
	if err != nil {
		t.Fatalf("failed to load example config: %v", err)
	}
	if cfg.Server.Listen != ":9108" {
		t.Fatalf("expected listen :9108, got %q", cfg.Server.Listen)
	}
	if len(cfg.Targets) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(cfg.Targets))
	}
	if cfg.Targets[0].BaseURL != "http://127.0.0.1:18000" {
		t.Fatalf("expected custom port URL http://127.0.0.1:18000, got %q", cfg.Targets[0].BaseURL)
	}
	if cfg.Targets[0].APIKey != "sk-test-token" {
		t.Fatalf("expected env-expanded API key, got %q", cfg.Targets[0].APIKey)
	}
	if cfg.Targets[1].Engine != "ollama" || cfg.Targets[1].BaseURL != "http://127.0.0.1:21434" {
		t.Fatalf("unexpected second target: %+v", cfg.Targets[1])
	}
	if cfg.Notify.Feishu.WebhookURL != "https://open.feishu.cn/open-apis/bot/v2/hook/demo" {
		t.Fatalf("expected expanded Feishu webhook, got %q", cfg.Notify.Feishu.WebhookURL)
	}
}

func TestParseCustomPortAndValidation(t *testing.T) {
	raw := `
server:
  listen: "127.0.0.1:19108"
targets:
  - name: "custom-sglang"
    engine: "sglang"
    base_url: "10.0.0.12:31000/llm"
    probe:
      l2_enabled: true
    heal:
      enabled: true
      type: "command"
      restart_command: "echo restarted"
`
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if cfg.Targets[0].BaseURL != "http://10.0.0.12:31000/llm" {
		t.Fatalf("expected normalized http URL, got %q", cfg.Targets[0].BaseURL)
	}
	if cfg.Targets[0].Heal.FailureThreshold != 3 {
		t.Fatalf("expected default failure_threshold=3, got %d", cfg.Targets[0].Heal.FailureThreshold)
	}
}

func TestParseValidationErrors(t *testing.T) {
	badConfigs := []string{
		`targets:
  - name: "dup"
    base_url: "http://127.0.0.1:8000"
  - name: "dup"
    base_url: "http://127.0.0.1:8001"`,
		`targets:
  - name: "missing-container"
    base_url: "http://127.0.0.1:8000"
    heal:
      enabled: true
      type: "docker"`,
		`targets:
  - name: "bad-engine"
    engine: "unknown-engine"
    base_url: "http://127.0.0.1:8000"`,
	}
	for i, raw := range badConfigs {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("case %d: expected validation error, got nil", i)
		}
	}
}

func TestParseJSONConfig(t *testing.T) {
	raw := `{"server":{"listen":":9199"},"targets":[{"name":"local","base_url":"http://127.0.0.1:18888"}]}`
	cfg, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("expected valid JSON config, got error: %v", err)
	}
	if cfg.Server.Listen != ":9199" || len(cfg.Targets) != 1 || cfg.Targets[0].BaseURL != "http://127.0.0.1:18888" {
		t.Fatalf("unexpected parsed JSON config: %+v", cfg)
	}
}

func TestExpandEnvDefault(t *testing.T) {
	_ = os.Unsetenv("LLM_OPS_UNSET_VAR")
	if got := ExpandEnv("${LLM_OPS_UNSET_VAR:-fallback}"); got != "fallback" {
		t.Fatalf("expected fallback, got %q", got)
	}
}
