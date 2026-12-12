package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"llm-ops/internal/config"
)

// Event represents a normalized alert or self-healing notification message.
type Event struct {
	Title     string            `json:"title"`
	Severity  string            `json:"severity"` // critical | warning | info | resolved
	Status    string            `json:"status"`   // firing | resolved | healing | healed | failed
	Target    string            `json:"target,omitempty"`
	Summary   string            `json:"summary"`
	Details   string            `json:"details,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

// AlertmanagerPayload matches Alertmanager v4 webhook JSON format.
type AlertmanagerPayload struct {
	Version           string              `json:"version"`
	Status            string              `json:"status"`
	Receiver          string              `json:"receiver"`
	GroupLabels       map[string]string   `json:"groupLabels"`
	CommonLabels      map[string]string   `json:"commonLabels"`
	CommonAnnotations map[string]string   `json:"commonAnnotations"`
	ExternalURL       string              `json:"externalURL"`
	Alerts            []AlertmanagerAlert `json:"alerts"`
}

type AlertmanagerAlert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
}

// Dispatcher fans out Events to all enabled notification channels.
type Dispatcher struct {
	cfg        config.NotifyConfig
	httpClient *http.Client
	logger     *slog.Logger
}

// NewDispatcher constructs a multi-channel alert dispatcher.
func NewDispatcher(cfg config.NotifyConfig, logger *slog.Logger) *Dispatcher {
	timeout := config.ParseDurationOr(cfg.Timeout, 10*time.Second)
	return &Dispatcher{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: timeout,
		},
		logger: logger,
	}
}

// EnabledChannels lists names of active notification channels.
func (d *Dispatcher) EnabledChannels() []string {
	var out []string
	if d.cfg.Feishu.Enabled && d.cfg.Feishu.WebhookURL != "" {
		out = append(out, "feishu")
	}
	if d.cfg.DingTalk.Enabled && d.cfg.DingTalk.WebhookURL != "" {
		out = append(out, "dingtalk")
	}
	if d.cfg.WeCom.Enabled && d.cfg.WeCom.WebhookURL != "" {
		out = append(out, "wecom")
	}
	if d.cfg.Telegram.Enabled && d.cfg.Telegram.BotToken != "" && d.cfg.Telegram.ChatID != "" {
		out = append(out, "telegram")
	}
	if d.cfg.Slack.Enabled && d.cfg.Slack.WebhookURL != "" {
		out = append(out, "slack")
	}
	if d.cfg.Email.Enabled && d.cfg.Email.SMTPHost != "" && len(d.cfg.Email.To) > 0 {
		out = append(out, "email")
	}
	if d.cfg.Webhook.Enabled && d.cfg.Webhook.URL != "" {
		out = append(out, "webhook")
	}
	return out
}

// Send dispatches an Event to every enabled channel and returns per-channel results.
func (d *Dispatcher) Send(ctx context.Context, ev Event) map[string]string {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	if d.cfg.TitlePrefix != "" && !strings.HasPrefix(ev.Title, d.cfg.TitlePrefix) {
		ev.Title = d.cfg.TitlePrefix + " " + ev.Title
	}

	results := make(map[string]string)

	if d.cfg.Feishu.Enabled && d.cfg.Feishu.WebhookURL != "" {
		results["feishu"] = wrapSendResult(d.sendFeishu(ctx, ev))
	}
	if d.cfg.DingTalk.Enabled && d.cfg.DingTalk.WebhookURL != "" {
		results["dingtalk"] = wrapSendResult(d.sendDingTalk(ctx, ev))
	}
	if d.cfg.WeCom.Enabled && d.cfg.WeCom.WebhookURL != "" {
		results["wecom"] = wrapSendResult(d.sendWeCom(ctx, ev))
	}
	if d.cfg.Telegram.Enabled && d.cfg.Telegram.BotToken != "" && d.cfg.Telegram.ChatID != "" {
		results["telegram"] = wrapSendResult(d.sendTelegram(ctx, ev))
	}
	if d.cfg.Slack.Enabled && d.cfg.Slack.WebhookURL != "" {
		results["slack"] = wrapSendResult(d.sendSlack(ctx, ev))
	}
	if d.cfg.Email.Enabled && d.cfg.Email.SMTPHost != "" && len(d.cfg.Email.To) > 0 {
		results["email"] = wrapSendResult(d.sendEmail(ev))
	}
	if d.cfg.Webhook.Enabled && d.cfg.Webhook.URL != "" {
		results["webhook"] = wrapSendResult(d.sendWebhook(ctx, ev))
	}

	for ch, status := range results {
		if status != "ok" && d.logger != nil {
			d.logger.Warn("notification channel delivery failed", "channel", ch, "error", status)
		}
	}
	return results
}

func wrapSendResult(err error) string {
	if err != nil {
		return err.Error()
	}
	return "ok"
}

// FormatAlertmanagerEvent converts an Alertmanager webhook payload into a crisp Event.
func FormatAlertmanagerEvent(payload AlertmanagerPayload) Event {
	alertName := payload.CommonLabels["alertname"]
	if alertName == "" && len(payload.Alerts) > 0 {
		alertName = payload.Alerts[0].Labels["alertname"]
	}
	if alertName == "" {
		alertName = "SystemAlert"
	}

	severity := strings.ToLower(payload.CommonLabels["severity"])
	if severity == "" && len(payload.Alerts) > 0 {
		severity = strings.ToLower(payload.Alerts[0].Labels["severity"])
	}
	if payload.Status == "resolved" {
		severity = "resolved"
	} else if severity == "" {
		severity = "warning"
	}

	isResolved := strings.EqualFold(payload.Status, "resolved")
	statusLabel := "告警触发"
	if isResolved {
		statusLabel = "告警恢复"
	}

	commonTarget := payload.CommonLabels["target"]
	if commonTarget == "" && payload.CommonLabels["gpu"] != "" {
		commonTarget = "GPU-" + payload.CommonLabels["gpu"]
	}

	var lines []string
	var firstDuration string
	for i, a := range payload.Alerts {
		if i >= 10 {
			lines = append(lines, fmt.Sprintf("... 共 %d 条告警，已省略其余项", len(payload.Alerts)))
			break
		}
		name := a.Labels["alertname"]
		target := a.Labels["target"]
		if target == "" {
			target = a.Labels["gpu"]
			if target != "" {
				target = "GPU-" + target
			}
		}
		if target == "" {
			target = a.Labels["instance"]
		}

		alertResolved := isResolved || strings.EqualFold(a.Status, "resolved")
		line := fmt.Sprintf("- **%s**", name)
		if target != "" {
			line += fmt.Sprintf(" [%s]", target)
		}

		if alertResolved {
			durStr := ""
			if !a.StartsAt.IsZero() && !a.EndsAt.IsZero() && a.EndsAt.After(a.StartsAt) {
				durStr = formatChineseDuration(a.EndsAt.Sub(a.StartsAt))
				if firstDuration == "" {
					firstDuration = durStr
				}
			}
			if durStr != "" {
				line += fmt.Sprintf(": 已恢复正常（触发 %s → 恢复 %s，故障持续 %s）",
					a.StartsAt.Local().Format("15:04:05"),
					a.EndsAt.Local().Format("15:04:05"),
					durStr,
				)
			} else {
				line += ": 已恢复正常，告警条件已解除。"
			}
		} else {
			summary := a.Annotations["summary"]
			desc := a.Annotations["description"]
			if summary != "" {
				line += ": " + summary
			}
			if desc != "" && desc != summary {
				line += "\n  " + desc
			}
		}
		lines = append(lines, line)
	}

	var summary string
	if isResolved {
		if commonTarget != "" {
			summary = fmt.Sprintf("目标 %s 已恢复正常（%s 已解除）", commonTarget, alertName)
		} else {
			summary = fmt.Sprintf("服务已恢复正常（%s 已解除，共 %d 条）", alertName, len(payload.Alerts))
		}
		if firstDuration != "" {
			summary += fmt.Sprintf("，本次故障持续 %s", firstDuration)
		}
	} else {
		summary = payload.CommonAnnotations["summary"]
		if summary == "" {
			summary = fmt.Sprintf("%s：%s（共 %d 条）", statusLabel, alertName, len(payload.Alerts))
		}
	}

	titlePrefixIcon := "⚠️ "
	switch severity {
	case "critical":
		titlePrefixIcon = "🔴 "
	case "warning":
		titlePrefixIcon = "🟠 "
	case "resolved":
		titlePrefixIcon = "✅ "
	}

	return Event{
		Title:     fmt.Sprintf("%s[%s] %s", titlePrefixIcon, statusLabel, alertName),
		Severity:  severity,
		Status:    payload.Status,
		Target:    commonTarget,
		Summary:   summary,
		Details:   strings.Join(lines, "\n"),
		Labels:    payload.CommonLabels,
		Timestamp: time.Now(),
	}
}

func formatChineseDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Second {
		return "不足1秒"
	}
	hours := int(d.Hours())
	mins := int(d.Minutes()) % 60
	secs := int(d.Seconds()) % 60
	switch {
	case hours > 0:
		return fmt.Sprintf("%d小时%d分%d秒", hours, mins, secs)
	case mins > 0:
		if secs == 0 {
			return fmt.Sprintf("%d分钟", mins)
		}
		return fmt.Sprintf("%d分%d秒", mins, secs)
	default:
		return fmt.Sprintf("%d秒", secs)
	}
}

func (d *Dispatcher) sendFeishu(ctx context.Context, ev Event) error {
	headerColor := "blue"
	stateText := "ℹ️ 通知"
	switch strings.ToLower(ev.Severity) {
	case "critical":
		headerColor = "red"
		stateText = "🔴 严重告警 (Critical)"
	case "warning":
		headerColor = "orange"
		stateText = "🟠 预警 (Warning)"
	case "resolved":
		headerColor = "green"
		stateText = "✅ 已恢复正常 (Resolved)"
	}

	fields := []any{
		map[string]any{
			"is_short": true,
			"text": map[string]any{
				"tag":     "lark_md",
				"content": fmt.Sprintf("**当前状态**\n%s", stateText),
			},
		},
		map[string]any{
			"is_short": true,
			"text": map[string]any{
				"tag":     "lark_md",
				"content": fmt.Sprintf("**通知时间**\n%s", ev.Timestamp.Format("2006-01-02 15:04:05")),
			},
		},
	}
	if ev.Target != "" {
		fields = append(fields, map[string]any{
			"is_short": true,
			"text": map[string]any{
				"tag":     "lark_md",
				"content": fmt.Sprintf("**目标对象**\n%s", ev.Target),
			},
		})
	}

	elements := []any{
		map[string]any{
			"tag":    "div",
			"fields": fields,
		},
		map[string]any{
			"tag": "hr",
		},
		map[string]any{
			"tag": "div",
			"text": map[string]any{
				"tag":     "lark_md",
				"content": fmt.Sprintf("**结论摘要**\n%s", ev.Summary),
			},
		},
	}
	if ev.Details != "" {
		elements = append(elements, map[string]any{
			"tag": "div",
			"text": map[string]any{
				"tag":     "lark_md",
				"content": fmt.Sprintf("**明细记录**\n%s", ev.Details),
			},
		})
	}
	elements = append(elements, map[string]any{
		"tag": "note",
		"elements": []any{
			map[string]any{
				"tag":     "plain_text",
				"content": "LLM-Ops 轻量大模型运维与防挂自愈平台",
			},
		},
	})

	body := map[string]any{
		"msg_type": "interactive",
		"card": map[string]any{
			"header": map[string]any{
				"template": headerColor,
				"title": map[string]any{
					"tag":     "plain_text",
					"content": ev.Title,
				},
			},
			"elements": elements,
		},
	}

	if d.cfg.Feishu.Secret != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		sign, err := signFeishu(d.cfg.Feishu.Secret, ts)
		if err != nil {
			return err
		}
		body["timestamp"] = ts
		body["sign"] = sign
	}

	return d.postJSONCheckCode(ctx, d.cfg.Feishu.WebhookURL, body, nil, "code")
}

func signFeishu(secret, timestamp string) (string, error) {
	stringToSign := timestamp + "\n" + secret
	h := hmac.New(sha256.New, []byte(stringToSign))
	if _, err := h.Write(nil); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

func (d *Dispatcher) sendDingTalk(ctx context.Context, ev Event) error {
	targetURL := d.cfg.DingTalk.WebhookURL
	if d.cfg.DingTalk.Secret != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		sign := signDingTalk(d.cfg.DingTalk.Secret, ts)
		sep := "?"
		if strings.Contains(targetURL, "?") {
			sep = "&"
		}
		targetURL = fmt.Sprintf("%s%stimestamp=%s&sign=%s", targetURL, sep, ts, url.QueryEscape(sign))
	}

	md := fmt.Sprintf("### %s\n\n- **状态**: %s (%s)\n- **摘要**: %s\n- **时间**: %s",
		ev.Title, ev.Status, ev.Severity, ev.Summary, ev.Timestamp.Format("2006-01-02 15:04:05"))
	if ev.Target != "" {
		md += fmt.Sprintf("\n- **目标模型**: %s", ev.Target)
	}
	if ev.Details != "" {
		md += "\n\n" + ev.Details
	}

	body := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"title": ev.Title,
			"text":  md,
		},
	}
	return d.postJSONCheckCode(ctx, targetURL, body, nil, "errcode")
}

func signDingTalk(secret, timestampMs string) string {
	stringToSign := timestampMs + "\n" + secret
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func (d *Dispatcher) sendWeCom(ctx context.Context, ev Event) error {
	colorTag := "info"
	switch strings.ToLower(ev.Severity) {
	case "critical", "warning":
		colorTag = "warning"
	case "resolved":
		colorTag = "info"
	}

	md := fmt.Sprintf("## <font color=\"%s\">%s</font>\n> **摘要**: %s\n> **时间**: %s",
		colorTag, ev.Title, ev.Summary, ev.Timestamp.Format("2006-01-02 15:04:05"))
	if ev.Target != "" {
		md += fmt.Sprintf("\n> **目标模型**: %s", ev.Target)
	}
	if ev.Details != "" {
		md += "\n\n" + ev.Details
	}

	body := map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]any{
			"content": md,
		},
	}
	return d.postJSONCheckCode(ctx, d.cfg.WeCom.WebhookURL, body, nil, "errcode")
}

func (d *Dispatcher) sendTelegram(ctx context.Context, ev Event) error {
	base := strings.TrimRight(d.cfg.Telegram.APIBase, "/")
	if base == "" {
		base = "https://api.telegram.org"
	}
	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", base, d.cfg.Telegram.BotToken)

	text := fmt.Sprintf("<b>%s</b>\n<b>状态:</b> %s (%s)\n<b>摘要:</b> %s\n<b>时间:</b> %s",
		escapeHTML(ev.Title), escapeHTML(ev.Status), escapeHTML(ev.Severity),
		escapeHTML(ev.Summary), ev.Timestamp.Format("2006-01-02 15:04:05"))
	if ev.Target != "" {
		text += fmt.Sprintf("\n<b>目标:</b> <code>%s</code>", escapeHTML(ev.Target))
	}
	if ev.Details != "" {
		text += "\n\n<pre>" + escapeHTML(ev.Details) + "</pre>"
	}

	body := map[string]any{
		"chat_id":    d.cfg.Telegram.ChatID,
		"text":       text,
		"parse_mode": "HTML",
	}
	return d.postJSON(ctx, endpoint, body, nil)
}

func (d *Dispatcher) sendSlack(ctx context.Context, ev Event) error {
	color := "#2196F3"
	switch strings.ToLower(ev.Severity) {
	case "critical":
		color = "#D32F2F"
	case "warning":
		color = "#FF9800"
	case "resolved":
		color = "#2E7D32"
	}

	text := ev.Summary
	if ev.Details != "" {
		text += "\n" + ev.Details
	}

	body := map[string]any{
		"attachments": []any{
			map[string]any{
				"color": color,
				"title": ev.Title,
				"text":  text,
				"ts":    ev.Timestamp.Unix(),
			},
		},
	}
	return d.postJSON(ctx, d.cfg.Slack.WebhookURL, body, nil)
}

func (d *Dispatcher) sendEmail(ev Event) error {
	cfg := d.cfg.Email
	addr := fmt.Sprintf("%s:%d", cfg.SMTPHost, cfg.SMTPPort)
	from := cfg.From
	if from == "" {
		from = cfg.Username
	}
	var recipients []string
	for _, r := range cfg.To {
		r = strings.TrimSpace(r)
		if r != "" {
			recipients = append(recipients, r)
		}
	}
	if len(recipients) == 0 {
		return fmt.Errorf("email recipients list is empty")
	}

	bodyText := fmt.Sprintf("标题: %s\n状态: %s (%s)\n目标: %s\n时间: %s\n\n摘要:\n%s\n\n详情:\n%s\n",
		ev.Title, ev.Status, ev.Severity, ev.Target, ev.Timestamp.Format("2006-01-02 15:04:05"), ev.Summary, ev.Details)

	msg := strings.Join([]string{
		"From: " + from,
		"To: " + strings.Join(recipients, ", "),
		"Subject: " + mime.BEncoding.Encode("UTF-8", ev.Title),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"",
		bodyText,
	}, "\r\n")

	var auth smtp.Auth
	if cfg.Username != "" {
		auth = smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.SMTPHost)
	}

	if cfg.UseTLS {
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: cfg.SMTPHost})
		if err != nil {
			return fmt.Errorf("smtp tls dial: %w", err)
		}
		defer conn.Close()
		client, err := smtp.NewClient(conn, cfg.SMTPHost)
		if err != nil {
			return fmt.Errorf("smtp new client: %w", err)
		}
		defer client.Quit()
		if auth != nil {
			if err := client.Auth(auth); err != nil {
				return fmt.Errorf("smtp auth: %w", err)
			}
		}
		if err := client.Mail(from); err != nil {
			return err
		}
		for _, rcpt := range recipients {
			if err := client.Rcpt(rcpt); err != nil {
				return err
			}
		}
		w, err := client.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write([]byte(msg)); err != nil {
			return err
		}
		return w.Close()
	}

	return smtp.SendMail(addr, auth, from, recipients, []byte(msg))
}

func (d *Dispatcher) sendWebhook(ctx context.Context, ev Event) error {
	headers := map[string]string{}
	if d.cfg.Webhook.BearerToken != "" {
		headers["Authorization"] = "Bearer " + d.cfg.Webhook.BearerToken
	}
	return d.postJSON(ctx, d.cfg.Webhook.URL, ev, headers)
}

func (d *Dispatcher) postJSON(ctx context.Context, endpoint string, payload any, headers map[string]string) error {
	_, err := d.postJSONRaw(ctx, endpoint, payload, headers)
	return err
}

func (d *Dispatcher) postJSONCheckCode(ctx context.Context, endpoint string, payload any, headers map[string]string, codeField string) error {
	respBody, err := d.postJSONRaw(ctx, endpoint, payload, headers)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(respBody)) == 0 {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil
	}
	if rawCode, ok := parsed[codeField]; ok {
		if num, ok := rawCode.(float64); ok && int(num) != 0 {
			return fmt.Errorf("provider error (%s=%d): %s", codeField, int(num), strings.TrimSpace(string(respBody)))
		}
	}
	return nil
}

func (d *Dispatcher) postJSONRaw(ctx context.Context, endpoint string, payload any, headers map[string]string) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return respBody, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return respBody, nil
}

func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
