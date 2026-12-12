package probe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"llm-ops/internal/config"
	"llm-ops/internal/metrics"
)

// TargetStatus summarizes the latest observed probe health for one LLM endpoint.
type TargetStatus struct {
	Name                string        `json:"name"`
	Engine              string        `json:"engine"`
	BaseURL             string        `json:"base_url"`
	MetricsURL          string        `json:"metrics_url,omitempty"`
	ActiveModel         string        `json:"active_model,omitempty"`
	LoadedModelsCount   int           `json:"loaded_models_count"`
	L1Up                bool          `json:"l1_up"`
	L1LatencyMs         float64       `json:"l1_latency_ms"`
	L1HTTPStatus        int           `json:"l1_http_status"`
	L1LastError         string        `json:"l1_last_error,omitempty"`
	L1CheckedAt         time.Time     `json:"l1_checked_at,omitempty"`
	L2Enabled           bool          `json:"l2_enabled"`
	L2Up                bool          `json:"l2_up"`
	L2TTFTMs            float64       `json:"l2_ttft_ms"`
	L2LastError         string        `json:"l2_last_error,omitempty"`
	L2CheckedAt         time.Time     `json:"l2_checked_at,omitempty"`
	MetricsScrapable    bool          `json:"metrics_scrapable"`
	EngineMetrics       EngineMetrics `json:"engine_metrics"`
	ConsecutiveFailures int           `json:"consecutive_failures"`
}

// FailureCallback is invoked whenever a probe completes so the healer can evaluate recovery.
type FailureCallback func(target config.TargetConfig, layer string, healthy bool, reason string)

// TargetProber runs L1, L2, and L3 checks against a single configured LLM endpoint.
type TargetProber struct {
	cfg        config.TargetConfig
	reg        *metrics.Registry
	logger     *slog.Logger
	onResult   FailureCallback
	httpClient *http.Client

	mu     sync.RWMutex
	status TargetStatus
}

// NewTargetProber initializes a prober for one LLM target on any custom port/path.
func NewTargetProber(cfg config.TargetConfig, reg *metrics.Registry, logger *slog.Logger, onResult FailureCallback) *TargetProber {
	return &TargetProber{
		cfg:      cfg,
		reg:      reg,
		logger:   logger,
		onResult: onResult,
		httpClient: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        8,
				IdleConnTimeout:     60 * time.Second,
				DisableKeepAlives:   false,
				TLSHandshakeTimeout: 5 * time.Second,
			},
		},
		status: TargetStatus{
			Name:       cfg.Name,
			Engine:     cfg.Engine,
			BaseURL:    cfg.BaseURL,
			MetricsURL: cfg.MetricsURL,
			ActiveModel: cfg.Model,
			L2Enabled:  cfg.Probe.L2Enabled,
			L2Up:       true, // assume healthy until first L2 probe completes
		},
	}
}

// Config returns the target's static configuration.
func (p *TargetProber) Config() config.TargetConfig {
	return p.cfg
}

// Status returns a thread-safe snapshot of the target's live status.
func (p *TargetProber) Status() TargetStatus {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.status
}

// Run starts the background L1/L3 and L2 probing loops until ctx is canceled.
func (p *TargetProber) Run(ctx context.Context) {
	l1Interval := config.ParseDurationOr(p.cfg.Probe.L1Interval, 15*time.Second)
	l2Interval := config.ParseDurationOr(p.cfg.Probe.L2Interval, 60*time.Second)

	// Run initial L1 + L3 immediately so dashboards populate right away.
	p.ProbeL1AndL3(ctx)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(l1Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.ProbeL1AndL3(ctx)
			}
		}
	}()

	if p.cfg.Probe.L2Enabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Brief stagger so initial L1 auto-discovers model ID & engine first.
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				p.ProbeL2(ctx)
			}

			ticker := time.NewTicker(l2Interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					p.ProbeL2(ctx)
				}
			}
		}()
	}

	wg.Wait()
}

// ProbeL1AndL3 runs L1 liveness, auto-fingerprinting/model discovery, and L3 native metrics scrape.
func (p *TargetProber) ProbeL1AndL3(ctx context.Context) {
	timeout := config.ParseDurationOr(p.cfg.Probe.L1Timeout, 5*time.Second)
	pCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	engine := p.currentEngine()
	healthURLs := p.candidateHealthURLs(engine)

	var lastErr error
	httpCode := 0
	l1OK := false

	for _, u := range healthURLs {
		code, _, err := p.doGET(pCtx, u, 64*1024)
		httpCode = code
		if err == nil && code >= 200 && code < 400 {
			l1OK = true
			lastErr = nil
			break
		}
		if err != nil {
			lastErr = err
		} else {
			lastErr = fmt.Errorf("HTTP %d from %s", code, u)
		}
	}
	latency := time.Since(start)

	// Discover engine & active model name when healthy
	activeModel := p.currentModel()
	loadedModels := 0
	if l1OK {
		detectedEngine, models := p.discoverModelMetadata(ctx, engine)
		if detectedEngine != "" && (engine == "auto" || engine == "") {
			engine = detectedEngine
		}
		loadedModels = len(models)
		if activeModel == "" && len(models) > 0 {
			activeModel = models[0]
		}
	}

	// Scrape L3 native engine metrics when healthy
	var engMetrics EngineMetrics
	metricsScrapable := false
	resolvedMetricsURL := p.cfg.MetricsURL
	if l1OK {
		em, mURL, ok := p.scrapeEngineMetrics(ctx, engine)
		if ok {
			engMetrics = em
			metricsScrapable = true
			if mURL != "" {
				resolvedMetricsURL = mURL
			}
			if em.DetectedEngine != "" && (engine == "auto" || engine == "" || engine == "openai") {
				engine = em.DetectedEngine
			}
		}
	}

	if engine == "" {
		engine = "auto"
	}

	p.mu.Lock()
	p.status.Engine = engine
	p.status.ActiveModel = activeModel
	if loadedModels > 0 {
		p.status.LoadedModelsCount = loadedModels
	}
	p.status.L1Up = l1OK
	p.status.L1LatencyMs = float64(latency.Microseconds()) / 1000.0
	p.status.L1HTTPStatus = httpCode
	p.status.L1CheckedAt = time.Now()
	p.status.MetricsScrapable = metricsScrapable
	if resolvedMetricsURL != "" {
		p.status.MetricsURL = resolvedMetricsURL
	}
	if metricsScrapable {
		p.status.EngineMetrics = engMetrics
	}
	if l1OK {
		p.status.L1LastError = ""
	} else if lastErr != nil {
		p.status.L1LastError = lastErr.Error()
	}
	if !l1OK {
		p.status.ConsecutiveFailures++
	} else if !p.cfg.Probe.L2Enabled || p.status.L2Up {
		p.status.ConsecutiveFailures = 0
	}
	p.mu.Unlock()

	p.exportL1AndL3Metrics(engine, l1OK, latency.Seconds(), httpCode, loadedModels, engMetrics, metricsScrapable)

	if p.onResult != nil {
		reason := ""
		if lastErr != nil {
			reason = fmt.Sprintf("L1 health check failed: %v", lastErr)
		}
		p.onResult(p.cfg, "l1", l1OK, reason)
	}
}

// ProbeL2 executes a minimal real inference request (max_tokens=1) to detect silent hangs / deadlocks and measure TTFT.
func (p *TargetProber) ProbeL2(ctx context.Context) {
	// Skip L2 if L1 is already down to avoid noisy duplicate failure reasons
	st := p.Status()
	if !st.L1Up {
		p.exportL2Metrics(st.Engine, false, 0)
		return
	}

	timeout := config.ParseDurationOr(p.cfg.Probe.L2Timeout, 25*time.Second)
	pCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	engine := st.Engine
	model := st.ActiveModel
	if model == "" {
		_, models := p.discoverModelMetadata(pCtx, engine)
		if len(models) > 0 {
			model = models[0]
			p.mu.Lock()
			p.status.ActiveModel = model
			p.mu.Unlock()
		}
	}
	if model == "" {
		// Cannot run semantic inference without knowing a loaded model ID
		if p.logger != nil {
			p.logger.Debug("skipping L2 probe: no model name configured or discovered yet", "target", p.cfg.Name)
		}
		return
	}

	var ttft time.Duration
	var err error
	if engine == "ollama" {
		ttft, err = p.probeOllamaInference(pCtx, model)
	} else {
		ttft, err = p.probeOpenAIInference(pCtx, model)
	}
	ok := err == nil

	p.mu.Lock()
	p.status.L2Up = ok
	p.status.L2CheckedAt = time.Now()
	if ok {
		p.status.L2TTFTMs = float64(ttft.Microseconds()) / 1000.0
		p.status.L2LastError = ""
		if p.status.L1Up {
			p.status.ConsecutiveFailures = 0
		}
	} else {
		p.status.L2LastError = err.Error()
		p.status.ConsecutiveFailures++
	}
	p.mu.Unlock()

	p.exportL2Metrics(engine, ok, ttft.Seconds())

	if p.onResult != nil {
		reason := ""
		if err != nil {
			reason = fmt.Sprintf("L2 inference probe failed (possible deadlock/hang): %v", err)
		}
		p.onResult(p.cfg, "l2", ok, reason)
	}
}

func (p *TargetProber) probeOpenAIInference(ctx context.Context, model string) (time.Duration, error) {
	endpoint := joinURLPath(p.cfg.BaseURL, "/v1/chat/completions")
	if strings.HasSuffix(p.cfg.BaseURL, "/v1") {
		endpoint = p.cfg.BaseURL + "/chat/completions"
	}

	payload := map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "user", "content": p.cfg.Probe.L2Prompt},
		},
		"max_tokens":  p.cfg.Probe.L2MaxTokens,
		"temperature": 0,
		"stream":      true,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	start := time.Now()
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		// Measure TTFT until first valid SSE data chunk arrives
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if strings.HasPrefix(line, "data:") {
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if data == "" {
					continue
				}
				// First token / SSE frame arrived
				return time.Since(start), nil
			}
		}
		if sErr := scanner.Err(); sErr != nil {
			return 0, fmt.Errorf("stream read error: %w", sErr)
		}
		return 0, fmt.Errorf("empty SSE response stream")
	}

	// Non-streaming JSON fallback
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return 0, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return 0, fmt.Errorf("empty completion response")
	}
	return time.Since(start), nil
}

func (p *TargetProber) probeOllamaInference(ctx context.Context, model string) (time.Duration, error) {
	endpoint := joinURLPath(p.cfg.BaseURL, "/api/generate")
	payload := map[string]any{
		"model":  model,
		"prompt": p.cfg.Probe.L2Prompt,
		"stream": false,
		"options": map[string]any{
			"num_predict": p.cfg.Probe.L2MaxTokens,
			"temperature": 0,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}

	start := time.Now()
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return 0, fmt.Errorf("invalid ollama JSON response: %w", err)
	}
	if errMsg, ok := parsed["error"].(string); ok && errMsg != "" {
		return 0, fmt.Errorf("ollama error: %s", errMsg)
	}
	return time.Since(start), nil
}

func (p *TargetProber) candidateHealthURLs(engine string) []string {
	if p.cfg.HealthPath != "" {
		return []string{joinURLPath(p.cfg.BaseURL, p.cfg.HealthPath)}
	}
	switch engine {
	case "ollama":
		return []string{
			joinURLPath(p.cfg.BaseURL, "/api/tags"),
			p.cfg.BaseURL + "/",
		}
	case "vllm", "sglang", "llamacpp", "tgi":
		return []string{
			joinURLPath(p.cfg.BaseURL, "/health"),
			joinURLPath(p.cfg.BaseURL, "/v1/models"),
		}
	case "xinference":
		return []string{
			joinURLPath(p.cfg.BaseURL, "/status"),
			joinURLPath(p.cfg.BaseURL, "/v1/models"),
		}
	default:
		// auto / openai / lmdeploy / localai
		return []string{
			joinURLPath(p.cfg.BaseURL, "/health"),
			joinURLPath(p.cfg.BaseURL, "/v1/models"),
			joinURLPath(p.cfg.BaseURL, "/api/tags"),
		}
	}
}

func (p *TargetProber) discoverModelMetadata(ctx context.Context, engine string) (string, []string) {
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// Try Ollama /api/tags first when engine is ollama or auto
	if engine == "ollama" || engine == "auto" {
		code, body, err := p.doGET(qCtx, joinURLPath(p.cfg.BaseURL, "/api/tags"), 256*1024)
		if err == nil && code == http.StatusOK {
			var tags struct {
				Models []struct {
					Name string `json:"name"`
				} `json:"models"`
			}
			if json.Unmarshal(body, &tags) == nil && (len(tags.Models) > 0 || strings.Contains(string(body), `"models"`)) {
				names := make([]string, 0, len(tags.Models))
				for _, m := range tags.Models {
					if m.Name != "" {
						names = append(names, m.Name)
					}
				}
				return "ollama", names
			}
		}
	}

	// OpenAI-compatible /v1/models (works for vLLM, SGLang, llama.cpp, TGI, Xinference, LMDeploy, LocalAI, Ollama)
	modelsURL := joinURLPath(p.cfg.BaseURL, "/v1/models")
	if strings.HasSuffix(p.cfg.BaseURL, "/v1") {
		modelsURL = p.cfg.BaseURL + "/models"
	}
	code, body, err := p.doGET(qCtx, modelsURL, 256*1024)
	if err == nil && code == http.StatusOK {
		var resp struct {
			Data []struct {
				ID      string `json:"id"`
				OwnedBy string `json:"owned_by"`
			} `json:"data"`
		}
		if json.Unmarshal(body, &resp) == nil && len(resp.Data) > 0 {
			names := make([]string, 0, len(resp.Data))
			detected := ""
			for _, item := range resp.Data {
				if item.ID != "" {
					names = append(names, item.ID)
				}
				owner := strings.ToLower(item.OwnedBy)
				switch {
				case strings.Contains(owner, "vllm"):
					detected = "vllm"
				case strings.Contains(owner, "sglang"):
					detected = "sglang"
				case strings.Contains(owner, "llamacpp"):
					detected = "llamacpp"
				case strings.Contains(owner, "lmdeploy"):
					detected = "lmdeploy"
				case strings.Contains(owner, "xinference"):
					detected = "xinference"
				}
			}
			if detected == "" && engine == "auto" {
				detected = "openai"
			}
			return detected, names
		}
	}

	return "", nil
}

func (p *TargetProber) scrapeEngineMetrics(ctx context.Context, engine string) (EngineMetrics, string, bool) {
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// Ollama exposes loaded models & VRAM via /api/ps rather than Prometheus /metrics
	if engine == "ollama" && p.cfg.MetricsURL == "" {
		code, body, err := p.doGET(qCtx, joinURLPath(p.cfg.BaseURL, "/api/ps"), 256*1024)
		if err == nil && code == http.StatusOK {
			if cnt, vram, ok := ParseOllamaPS(body); ok {
				return EngineMetrics{
					HasRequestsRunning: true,
					RequestsRunning:    float64(cnt),
					HasOllamaVRAM:      true,
					OllamaVRAMBytes:    vram,
					DetectedEngine:     "ollama",
				}, "", true
			}
		}
		return EngineMetrics{}, "", false
	}

	metricsURL := p.cfg.MetricsURL
	if metricsURL == "" {
		metricsURL = deriveDefaultMetricsURL(p.cfg.BaseURL)
	}
	if metricsURL == "" {
		return EngineMetrics{}, "", false
	}

	code, body, err := p.doGET(qCtx, metricsURL, 2*1024*1024)
	if err != nil || code != http.StatusOK {
		return EngineMetrics{}, "", false
	}
	text := string(body)
	if !strings.Contains(text, "# HELP") && !strings.Contains(text, "# TYPE") {
		return EngineMetrics{}, "", false
	}
	parsed := ParseEnginePrometheusMetrics(text)
	return parsed, metricsURL, true
}

func (p *TargetProber) exportL1AndL3Metrics(engine string, l1OK bool, l1LatencySec float64, httpCode int, loadedModels int, em EngineMetrics, hasEngineMetrics bool) {
	labels := map[string]string{
		"target": p.cfg.Name,
		"engine": engine,
	}
	up := 0.0
	if l1OK {
		up = 1.0
	}
	p.reg.SetGauge("llm_guard_target_up", "Whether the LLM target passed L1 health probe (1=up, 0=down).", labels, up)
	p.reg.SetGauge("llm_guard_l1_latency_seconds", "L1 health probe response latency in seconds.", labels, l1LatencySec)
	p.reg.SetGauge("llm_guard_l1_http_status", "HTTP status code returned by last L1 health probe.", labels, float64(httpCode))
	if loadedModels > 0 {
		p.reg.SetGauge("llm_guard_loaded_models", "Number of loaded models reported by the LLM endpoint.", labels, float64(loadedModels))
	}

	if hasEngineMetrics {
		if em.HasKVCache {
			p.reg.SetGauge("llm_guard_engine_kv_cache_usage_ratio", "Normalized KV Cache usage ratio (0-1) scraped from the LLM engine.", labels, em.KVCacheRatio)
		}
		if em.HasRequestsRunning {
			p.reg.SetGauge("llm_guard_engine_requests_running", "Active running inference requests reported by the LLM engine.", labels, em.RequestsRunning)
		}
		if em.HasRequestsWaiting {
			p.reg.SetGauge("llm_guard_engine_requests_waiting", "Queued/waiting inference requests reported by the LLM engine.", labels, em.RequestsWaiting)
		}
		if em.HasGenTokens {
			p.reg.SetCounter("llm_guard_engine_generation_tokens_total", "Cumulative output tokens generated by the LLM engine.", labels, em.GenTokensTotal)
		}
		if em.HasPromptTokens {
			p.reg.SetCounter("llm_guard_engine_prompt_tokens_total", "Cumulative prompt tokens processed by the LLM engine.", labels, em.PromptTokensTotal)
		}
		if em.HasOllamaVRAM {
			p.reg.SetGauge("llm_guard_engine_vram_bytes", "Model VRAM bytes reported by Ollama /api/ps.", labels, em.OllamaVRAMBytes)
		}
	}
}

func (p *TargetProber) exportL2Metrics(engine string, l2OK bool, ttftSec float64) {
	labels := map[string]string{
		"target": p.cfg.Name,
		"engine": engine,
	}
	up := 0.0
	if l2OK {
		up = 1.0
	}
	p.reg.SetGauge("llm_guard_l2_inference_up", "Whether the LLM target passed L2 real inference probe (1=healthy, 0=hang/error).", labels, up)
	if l2OK {
		p.reg.SetGauge("llm_guard_l2_ttft_seconds", "Time-to-first-token (TTFT) measured by L2 semantic inference probe in seconds.", labels, ttftSec)
	}
}

func (p *TargetProber) doGET(ctx context.Context, endpoint string, maxBytes int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	if p.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

func (p *TargetProber) currentEngine() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.status.Engine != "" {
		return p.status.Engine
	}
	return p.cfg.Engine
}

func (p *TargetProber) currentModel() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.status.ActiveModel != "" {
		return p.status.ActiveModel
	}
	return p.cfg.Model
}

func joinURLPath(baseURL, suffix string) string {
	base := strings.TrimRight(baseURL, "/")
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	return base + suffix
}

func deriveDefaultMetricsURL(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return ""
	}
	// Strip trailing /v1 if user passed http://host:port/v1 as base_url
	cleanPath := strings.TrimRight(u.Path, "/")
	cleanPath = strings.TrimSuffix(cleanPath, "/v1")
	u.Path = cleanPath + "/metrics"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
