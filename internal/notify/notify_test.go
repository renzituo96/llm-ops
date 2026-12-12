package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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

func TestFormatAlertmanagerEvent_ResolvedDoesNotRepeatFiringWording(t *testing.T) {
	start := time.Date(2026, 12, 12, 19, 54, 27, 0, time.UTC)
	end := start.Add(45 * time.Second)
	ev := FormatAlertmanagerEvent(AlertmanagerPayload{
		Status: "resolved",
		CommonLabels: map[string]string{
			"alertname": "LLMServiceDown",
			"severity":  "critical",
			"target":    "vllm-prod",
		},
		CommonAnnotations: map[string]string{
			"summary":     "大模型服务宕机：vllm-prod",
			"description": "目标模型 L1 健康检查持续 30 秒不可用，请检查进程或自动自愈状态。",
		},
		Alerts: []AlertmanagerAlert{
			{
				Status:   "resolved",
				StartsAt: start,
				EndsAt:   end,
				Labels:   map[string]string{"alertname": "LLMServiceDown", "target": "vllm-prod"},
				Annotations: map[string]string{
					"summary":     "大模型服务宕机：vllm-prod",
					"description": "目标模型 L1 健康检查持续 30 秒不可用，请检查进程或自动自愈状态。",
				},
			},
		},
	})
	if ev.Severity != "resolved" {
		t.Fatalf("expected severity resolved, got %q", ev.Severity)
	}
	if !strings.Contains(ev.Summary, "已恢复正常") || !strings.Contains(ev.Summary, "45秒") {
		t.Fatalf("expected resolved summary with duration, got %q", ev.Summary)
	}
	if strings.Contains(ev.Summary, "宕机") || strings.Contains(ev.Details, "宕机") || strings.Contains(ev.Details, "不可用") {
		t.Fatalf("resolved alert must NOT repeat firing failure wording: summary=%q details=%q", ev.Summary, ev.Details)
	}
}
