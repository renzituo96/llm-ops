package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// Config represents the complete llm-guard runtime configuration.
type Config struct {
	Server    ServerConfig    `json:"server"`
	Collector CollectorConfig `json:"collector"`
	Targets   []TargetConfig  `json:"targets"`
	Notify    NotifyConfig    `json:"notify"`
}

type ServerConfig struct {
	Listen           string `json:"listen"`
	LogLevel         string `json:"log_level"`
	IncidentDir      string `json:"incident_dir"`
	MaxIncidentFiles int    `json:"max_incident_files"`
}

type CollectorConfig struct {
	GPUEnabled     bool   `json:"gpu_enabled"`
	GPUInterval    string `json:"gpu_interval"`
	DockerEnabled  bool   `json:"docker_enabled"`
	DockerSocket   string `json:"docker_socket"`
	DockerInterval string `json:"docker_interval"`
}

type TargetConfig struct {
	Name       string      `json:"name"`
	Engine     string      `json:"engine"`      // auto | vllm | ollama | sglang | llamacpp | tgi | xinference | lmdeploy | localai | openai
	BaseURL    string      `json:"base_url"`    // Arbitrary host, custom port, and optional base path
	APIKey     string      `json:"api_key"`     // Optional Bearer token
	Model      string      `json:"model"`       // Optional; auto-discovered if empty
	HealthPath string      `json:"health_path"` // Optional custom health check path
	MetricsURL string      `json:"metrics_url"` // Optional custom Prometheus /metrics URL
	Probe      ProbeConfig `json:"probe"`
	Heal       HealConfig  `json:"heal"`
}

type ProbeConfig struct {
	L1Interval  string `json:"l1_interval"`
	L1Timeout   string `json:"l1_timeout"`
	L2Enabled   bool   `json:"l2_enabled"`
	L2Interval  string `json:"l2_interval"`
	L2Timeout   string `json:"l2_timeout"`
	L2Prompt    string `json:"l2_prompt"`
	L2MaxTokens int    `json:"l2_max_tokens"`
}

type HealConfig struct {
	Enabled          bool   `json:"enabled"`
	Type             string `json:"type"` // docker | systemd | command | none
	DockerContainer  string `json:"docker_container"`
	SystemdService   string `json:"systemd_service"`
	RestartCommand   string `json:"restart_command"`
	FailureThreshold int    `json:"failure_threshold"`
	Cooldown         string `json:"cooldown"`
	MaxRestarts      int    `json:"max_restarts"`
	RestartWindow    string `json:"restart_window"`
	SnapshotLines    int    `json:"snapshot_lines"`
}

type NotifyConfig struct {
	TitlePrefix string          `json:"title_prefix"`
	Timeout     string          `json:"timeout"`
	Feishu      FeishuConfig    `json:"feishu"`
	DingTalk    DingTalkConfig  `json:"dingtalk"`
	WeCom       WeComConfig     `json:"wecom"`
	Telegram    TelegramConfig  `json:"telegram"`
	Slack       SlackConfig     `json:"slack"`
	Email       EmailConfig     `json:"email"`
	Webhook     WebhookConfig   `json:"webhook"`
}

type FeishuConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
	Secret     string `json:"secret"`
}

type DingTalkConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
	Secret     string `json:"secret"`
}

type WeComConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
}

type TelegramConfig struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
	APIBase  string `json:"api_base"`
}

type SlackConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
}

type EmailConfig struct {
	Enabled  bool     `json:"enabled"`
	SMTPHost string   `json:"smtp_host"`
	SMTPPort int      `json:"smtp_port"`
	Username string   `json:"username"`
	Password string   `json:"password"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	UseTLS   bool     `json:"use_tls"`
}

type WebhookConfig struct {
	Enabled     bool   `json:"enabled"`
	URL         string `json:"url"`
	BearerToken string `json:"bearer_token"`
}

// DefaultConfig returns a Config populated with safe, lightweight defaults.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Listen:           ":9108",
			LogLevel:         "info",
			IncidentDir:      "./incidents",
			MaxIncidentFiles: 50,
		},
		Collector: CollectorConfig{
			GPUEnabled:     true,
			GPUInterval:    "15s",
			DockerEnabled:  true,
			DockerSocket:   "/var/run/docker.sock",
			DockerInterval: "15s",
		},
		Notify: NotifyConfig{
			TitlePrefix: "[LLM-Ops]",
			Timeout:     "10s",
			Telegram: TelegramConfig{
				APIBase: "https://api.telegram.org",
			},
			Email: EmailConfig{
				SMTPPort: 587,
			},
		},
	}
}

// Load reads and validates a YAML or JSON configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data)
}

// Parse parses YAML or JSON configuration bytes, applies defaults, and validates fields.
func Parse(data []byte) (*Config, error) {
	rawMap, err := ParseYAMLToMap(data)
	if err != nil {
		return nil, fmt.Errorf("parse config YAML: %w", err)
	}

	// Re-encode via JSON into typed structs for strict, zero-dependency field mapping.
	jsonBytes, err := json.Marshal(rawMap)
	if err != nil {
		return nil, fmt.Errorf("marshal intermediate config: %w", err)
	}

	cfg := DefaultConfig()
	if err := json.Unmarshal(jsonBytes, cfg); err != nil {
		return nil, fmt.Errorf("decode config fields: %w", err)
	}

	if err := cfg.ApplyDefaultsAndValidate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ApplyDefaultsAndValidate fills missing per-target defaults and validates all settings.
func (c *Config) ApplyDefaultsAndValidate() error {
	if c.Server.Listen == "" {
		c.Server.Listen = ":9108"
	}
	if c.Server.LogLevel == "" {
		c.Server.LogLevel = "info"
	}
	if c.Server.IncidentDir == "" {
		c.Server.IncidentDir = "./incidents"
	}
	if c.Server.MaxIncidentFiles <= 0 {
		c.Server.MaxIncidentFiles = 50
	}
	if c.Collector.GPUInterval == "" {
		c.Collector.GPUInterval = "15s"
	}
	if _, err := time.ParseDuration(c.Collector.GPUInterval); err != nil {
		return fmt.Errorf("invalid collector.gpu_interval %q: %w", c.Collector.GPUInterval, err)
	}
	if c.Collector.DockerSocket == "" {
		c.Collector.DockerSocket = "/var/run/docker.sock"
	}
	if c.Collector.DockerInterval == "" {
		c.Collector.DockerInterval = "15s"
	}
	if _, err := time.ParseDuration(c.Collector.DockerInterval); err != nil {
		return fmt.Errorf("invalid collector.docker_interval %q: %w", c.Collector.DockerInterval, err)
	}
	if c.Notify.TitlePrefix == "" {
		c.Notify.TitlePrefix = "[LLM-Ops]"
	}
	if c.Notify.Timeout == "" {
		c.Notify.Timeout = "10s"
	}
	if _, err := time.ParseDuration(c.Notify.Timeout); err != nil {
		return fmt.Errorf("invalid notify.timeout %q: %w", c.Notify.Timeout, err)
	}
	if c.Notify.Telegram.APIBase == "" {
		c.Notify.Telegram.APIBase = "https://api.telegram.org"
	}
	if c.Notify.Email.SMTPPort <= 0 {
		c.Notify.Email.SMTPPort = 587
	}

	seen := make(map[string]struct{}, len(c.Targets))
	for i := range c.Targets {
		t := &c.Targets[i]
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" {
			return fmt.Errorf("targets[%d].name must not be empty", i)
		}
		if _, exists := seen[t.Name]; exists {
			return fmt.Errorf("duplicate target name %q", t.Name)
		}
		seen[t.Name] = struct{}{}

		t.Engine = strings.ToLower(strings.TrimSpace(t.Engine))
		if t.Engine == "" {
			t.Engine = "auto"
		}
		if !isSupportedEngine(t.Engine) {
			return fmt.Errorf("target %q: unsupported engine %q", t.Name, t.Engine)
		}

		t.BaseURL = strings.TrimRight(strings.TrimSpace(t.BaseURL), "/")
		if t.BaseURL == "" {
			return fmt.Errorf("target %q: base_url must not be empty", t.Name)
		}
		if !strings.HasPrefix(t.BaseURL, "http://") && !strings.HasPrefix(t.BaseURL, "https://") {
			t.BaseURL = "http://" + t.BaseURL
		}
		if _, err := url.ParseRequestURI(t.BaseURL); err != nil {
			return fmt.Errorf("target %q: invalid base_url %q: %w", t.Name, t.BaseURL, err)
		}

		if t.MetricsURL != "" {
			t.MetricsURL = strings.TrimSpace(t.MetricsURL)
			if !strings.HasPrefix(t.MetricsURL, "http://") && !strings.HasPrefix(t.MetricsURL, "https://") {
				t.MetricsURL = "http://" + t.MetricsURL
			}
			if _, err := url.ParseRequestURI(t.MetricsURL); err != nil {
				return fmt.Errorf("target %q: invalid metrics_url %q: %w", t.Name, t.MetricsURL, err)
			}
		}

		// Probe defaults
		if t.Probe.L1Interval == "" {
			t.Probe.L1Interval = "15s"
		}
		if _, err := time.ParseDuration(t.Probe.L1Interval); err != nil {
			return fmt.Errorf("target %q: invalid probe.l1_interval: %w", t.Name, err)
		}
		if t.Probe.L1Timeout == "" {
			t.Probe.L1Timeout = "5s"
		}
		if _, err := time.ParseDuration(t.Probe.L1Timeout); err != nil {
			return fmt.Errorf("target %q: invalid probe.l1_timeout: %w", t.Name, err)
		}
		if t.Probe.L2Interval == "" {
			t.Probe.L2Interval = "60s"
		}
		if _, err := time.ParseDuration(t.Probe.L2Interval); err != nil {
			return fmt.Errorf("target %q: invalid probe.l2_interval: %w", t.Name, err)
		}
		if t.Probe.L2Timeout == "" {
			t.Probe.L2Timeout = "25s"
		}
		if _, err := time.ParseDuration(t.Probe.L2Timeout); err != nil {
			return fmt.Errorf("target %q: invalid probe.l2_timeout: %w", t.Name, err)
		}
		if t.Probe.L2Prompt == "" {
			t.Probe.L2Prompt = "hi"
		}
		if t.Probe.L2MaxTokens <= 0 {
			t.Probe.L2MaxTokens = 1
		}

		// Heal defaults
		t.Heal.Type = strings.ToLower(strings.TrimSpace(t.Heal.Type))
		if t.Heal.Type == "" {
			if t.Heal.DockerContainer != "" {
				t.Heal.Type = "docker"
			} else if t.Heal.SystemdService != "" {
				t.Heal.Type = "systemd"
			} else if t.Heal.RestartCommand != "" {
				t.Heal.Type = "command"
			} else {
				t.Heal.Type = "none"
			}
		}
		switch t.Heal.Type {
		case "docker", "systemd", "command", "none":
		default:
			return fmt.Errorf("target %q: unsupported heal.type %q", t.Name, t.Heal.Type)
		}
		if t.Heal.Enabled {
			if t.Heal.Type == "docker" && t.Heal.DockerContainer == "" {
				return fmt.Errorf("target %q: heal.docker_container required when heal.type=docker", t.Name)
			}
			if t.Heal.Type == "systemd" && t.Heal.SystemdService == "" {
				return fmt.Errorf("target %q: heal.systemd_service required when heal.type=systemd", t.Name)
			}
			if t.Heal.Type == "command" && t.Heal.RestartCommand == "" {
				return fmt.Errorf("target %q: heal.restart_command required when heal.type=command", t.Name)
			}
		}
		if t.Heal.FailureThreshold <= 0 {
			t.Heal.FailureThreshold = 3
		}
		if t.Heal.Cooldown == "" {
			t.Heal.Cooldown = "2m"
		}
		if _, err := time.ParseDuration(t.Heal.Cooldown); err != nil {
			return fmt.Errorf("target %q: invalid heal.cooldown: %w", t.Name, err)
		}
		if t.Heal.MaxRestarts <= 0 {
			t.Heal.MaxRestarts = 3
		}
		if t.Heal.RestartWindow == "" {
			t.Heal.RestartWindow = "15m"
		}
		if _, err := time.ParseDuration(t.Heal.RestartWindow); err != nil {
			return fmt.Errorf("target %q: invalid heal.restart_window: %w", t.Name, err)
		}
		if t.Heal.SnapshotLines <= 0 {
			t.Heal.SnapshotLines = 200
		}
	}
	return nil
}

func isSupportedEngine(engine string) bool {
	switch engine {
	case "auto", "vllm", "ollama", "sglang", "llamacpp", "tgi", "xinference", "lmdeploy", "localai", "openai":
		return true
	default:
		return false
	}
}

// ParseDurationOr parses a duration string with a fallback default.
func ParseDurationOr(raw string, fallback time.Duration) time.Duration {
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}
