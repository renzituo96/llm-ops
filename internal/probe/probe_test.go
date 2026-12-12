package probe

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"llm-ops/internal/config"
	"llm-ops/internal/metrics"
)

func TestParseEnginePrometheusMetrics_vLLM(t *testing.T) {
	sample := `
# HELP vllm:gpu_cache_usage_perc GPU KV-cache usage
# TYPE vllm:gpu_cache_usage_perc gauge
vllm:gpu_cache_usage_perc{model_name="Qwen2.5-72B"} 0.72
vllm:num_requests_running{model_name="Qwen2.5-72B"} 4
vllm:num_requests_waiting{model_name="Qwen2.5-72B"} 2
vllm:generation_tokens_total{model_name="Qwen2.5-72B"} 12345
`
	m := ParseEnginePrometheusMetrics(sample)
	if m.DetectedEngine != "vllm" {
		t.Fatalf("expected detected engine vllm, got %q", m.DetectedEngine)
	}
	if !m.HasKVCache || m.KVCacheRatio != 0.72 {
		t.Fatalf("expected kv cache 0.72, got %+v", m)
	}
	if m.RequestsRunning != 4 || m.RequestsWaiting != 2 || m.GenTokensTotal != 12345 {
		t.Fatalf("unexpected parsed vLLM metrics: %+v", m)
	}
}

func TestParseEnginePrometheusMetrics_SGLangAndLlamaCpp(t *testing.T) {
	sgl := `sglang:token_usage 0.45
sglang:num_running_reqs 3
sglang:num_queue_reqs 1`
	ms := ParseEnginePrometheusMetrics(sgl)
	if ms.DetectedEngine != "sglang" || ms.KVCacheRatio != 0.45 || ms.RequestsRunning != 3 || ms.RequestsWaiting != 1 {
		t.Fatalf("unexpected SGLang metrics: %+v", ms)
	}

	llama := `llamacpp:kv_cache_usage_ratio 0.31
llamacpp:requests_processing 2
llamacpp:tokens_predicted_total 999`
	ml := ParseEnginePrometheusMetrics(llama)
	if ml.DetectedEngine != "llamacpp" || ml.KVCacheRatio != 0.31 || ml.RequestsRunning != 2 || ml.GenTokensTotal != 999 {
		t.Fatalf("unexpected llama.cpp metrics: %+v", ml)
	}
}

func TestTargetProber_CustomPortL1L2L3(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"Qwen2.5-7B-Instruct","owned_by":"vllm"}]}`)
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "# TYPE vllm:gpu_cache_usage_perc gauge\nvllm:gpu_cache_usage_perc 0.55\nvllm:num_requests_running 2\n")
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cfg := config.TargetConfig{
		Name:    "custom-vllm",
		Engine:  "auto",
		BaseURL: ts.URL, // httptest binds a random custom port!
		Probe: config.ProbeConfig{
			L1Timeout:   "3s",
			L2Enabled:   true,
			L2Timeout:   "5s",
			L2Prompt:    "hi",
			L2MaxTokens: 1,
		},
	}

	reg := metrics.NewRegistry()
	prober := NewTargetProber(cfg, reg, nil, nil)
	ctx := context.Background()

	prober.ProbeL1AndL3(ctx)
	prober.ProbeL2(ctx)

	st := prober.Status()
	if !st.L1Up || !st.L2Up {
		t.Fatalf("expected L1 and L2 healthy, got %+v", st)
	}
	if st.Engine != "vllm" {
		t.Fatalf("expected auto-detected engine vllm, got %q", st.Engine)
	}
	if st.ActiveModel != "Qwen2.5-7B-Instruct" {
		t.Fatalf("expected auto-discovered model name, got %q", st.ActiveModel)
	}
	if !st.MetricsScrapable || st.EngineMetrics.KVCacheRatio != 0.55 {
		t.Fatalf("expected L3 engine metrics scraped, got %+v", st.EngineMetrics)
	}
}

func TestTargetProber_DetectsL2HangWhileL1Up(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"hung-model"}]}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		// Simulate silent deadlock / hang
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	})

	ts := httptest.NewServer(mux)
	defer ts.Close()

	cfg := config.TargetConfig{
		Name:    "hung-llm",
		Engine:  "vllm",
		BaseURL: ts.URL,
		Probe: config.ProbeConfig{
			L1Timeout:   "2s",
			L2Enabled:   true,
			L2Timeout:   "200ms",
			L2Prompt:    "hi",
			L2MaxTokens: 1,
		},
	}

	var callbackLayer string
	var callbackHealthy bool
	prober := NewTargetProber(cfg, metrics.NewRegistry(), nil, func(_ config.TargetConfig, layer string, healthy bool, _ string) {
		callbackLayer = layer
		callbackHealthy = healthy
	})

	prober.ProbeL1AndL3(context.Background())
	prober.ProbeL2(context.Background())

	st := prober.Status()
	if !st.L1Up {
		t.Fatalf("expected L1 up")
	}
	if st.L2Up {
		t.Fatalf("expected L2 hang detected (L2Up=false)")
	}
	if callbackLayer != "l2" || callbackHealthy {
		t.Fatalf("expected L2 unhealthy callback, got layer=%q healthy=%v", callbackLayer, callbackHealthy)
	}
}
