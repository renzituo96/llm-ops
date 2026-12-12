package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"llm-ops/internal/config"
)

func TestDispatcher_MultiChannelWebhookDelivery(t *testing.T) {
	var (
		mu       sync.Mutex
		received = make(map[string][]byte)
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received[r.URL.Path] = body
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	cfg := config.NotifyConfig{
		TitlePrefix: "[LLM-Ops]",
		Timeout:     "5s",
		Feishu:      config.FeishuConfig{Enabled: true, WebhookURL: ts.URL + "/feishu", Secret: "sec-feishu"},
		DingTalk:    config.DingTalkConfig{Enabled: true, WebhookURL: ts.URL + "/dingtalk", Secret: "SEC123"},
		WeCom:       config.WeComConfig{Enabled: true, WebhookURL: ts.URL + "/wecom"},
		Telegram:    config.TelegramConfig{Enabled: true, BotToken: "123:abc", ChatID: "-1001", APIBase: ts.URL},
		Slack:       config.SlackConfig{Enabled: true, WebhookURL: ts.URL + "/slack"},
		Webhook:     config.WebhookConfig{Enabled: true, URL: ts.URL + "/webhook"},
	}

	d := NewDispatcher(cfg, nil)
	res := d.Send(context.Background(), Event{
		Title:    "LLMServiceDown",
		Severity: "critical",
		Status:   "firing",
		Target:   "vllm-qwen",
		Summary:  "Model stopped responding on port 18000",
	})

	for _, ch := range []string{"feishu", "dingtalk", "wecom", "telegram", "slack", "webhook"} {
		if res[ch] != "ok" {
			t.Errorf("channel %s expected ok, got %q", ch, res[ch])
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received["/feishu"]) == 0 || len(received["/dingtalk"]) == 0 || len(received["/wecom"]) == 0 {
		t.Fatalf("expected payloads delivered to Feishu/DingTalk/WeCom")
	}
	var feishuPayload map[string]any
	if err := json.Unmarshal(received["/feishu"], &feishuPayload); err != nil {
		t.Fatalf("invalid Feishu JSON: %v", err)
	}
	if feishuPayload["sign"] == "" {
		t.Fatalf("expected Feishu HMAC signature to be populated")
	}
}

func TestFormatAlertmanagerEvent(t *testing.T) {
	ev := FormatAlertmanagerEvent(AlertmanagerPayload{
		Status: "firing",
		CommonLabels: map[string]string{
			"alertname": "LLMInferenceHang",
			"severity":  "critical",
			"target":    "vllm-prod",
		},
		CommonAnnotations: map[string]string{
			"summary": "L2 inference timed out",
		},
		Alerts: []AlertmanagerAlert{
			{
				Status: "firing",
				Labels: map[string]string{"alertname": "LLMInferenceHang", "target": "vllm-prod"},
				Annotations: map[string]string{
					"summary": "L2 inference timed out",
				},
			},
		},
	})
	if ev.Severity != "critical" || ev.Target != "vllm-prod" || ev.Status != "firing" {
		t.Fatalf("unexpected formatted event: %+v", ev)
	}
}

func TestDispatcher_DetectsFeishuProviderErrorCode(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":19024,"msg":"Key Words Not Found"}`))
	}))
	defer ts.Close()

	d := NewDispatcher(config.NotifyConfig{
		Timeout: "5s",
		Feishu:  config.FeishuConfig{Enabled: true, WebhookURL: ts.URL},
	}, nil)
	res := d.Send(context.Background(), Event{Title: "test", Severity: "info", Status: "test", Summary: "hi"})
	if res["feishu"] == "ok" {
		t.Fatalf("expected non-zero Feishu JSON code to be reported as error, got ok")
	}
}
