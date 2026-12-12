package probe

import (
	"bufio"
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// EngineMetrics holds unified, framework-agnostic LLM runtime metrics.
type EngineMetrics struct {
	HasKVCache          bool    `json:"has_kv_cache"`
	KVCacheRatio        float64 `json:"kv_cache_ratio"`         // 0.0 ~ 1.0
	HasRequestsRunning  bool    `json:"has_requests_running"`
	RequestsRunning     float64 `json:"requests_running"`
	HasRequestsWaiting  bool    `json:"has_requests_waiting"`
	RequestsWaiting     float64 `json:"requests_waiting"`
	HasGenTokens        bool    `json:"has_gen_tokens"`
	GenTokensTotal      float64 `json:"gen_tokens_total"`
	HasPromptTokens     bool    `json:"has_prompt_tokens"`
	PromptTokensTotal   float64 `json:"prompt_tokens_total"`
	HasOllamaVRAM       bool    `json:"has_ollama_vram"`
	OllamaVRAMBytes     float64 `json:"ollama_vram_bytes"`
	DetectedEngine      string  `json:"detected_engine,omitempty"`
}

// ParseEnginePrometheusMetrics extracts normalized LLM metrics from raw Prometheus /metrics text.
// Supports vLLM (v0/v1), SGLang, llama.cpp (llama-server), and HuggingFace TGI.
func ParseEnginePrometheusMetrics(raw string) EngineMetrics {
	var m EngineMetrics
	var kvSum float64
	var kvCount int

	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, val, ok := parsePromLine(line)
		if !ok || math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}

		// Detect framework prefix
		if m.DetectedEngine == "" {
			switch {
			case strings.HasPrefix(name, "vllm:"):
				m.DetectedEngine = "vllm"
			case strings.HasPrefix(name, "sglang:"):
				m.DetectedEngine = "sglang"
			case strings.HasPrefix(name, "llamacpp:"):
				m.DetectedEngine = "llamacpp"
			case strings.HasPrefix(name, "tgi_"):
				m.DetectedEngine = "tgi"
			}
		}

		switch name {
		// KV Cache usage ratio (normalize 0..100 percentages to 0..1 if > 1)
		case "vllm:gpu_cache_usage_perc",
			"vllm:kv_cache_usage_perc",
			"sglang:token_usage",
			"llamacpp:kv_cache_usage_ratio":
			ratio := val
			if ratio > 1.0 && ratio <= 100.0 {
				ratio = ratio / 100.0
			}
			kvSum += ratio
			kvCount++
			m.HasKVCache = true

		// Active / running requests
		case "vllm:num_requests_running",
			"sglang:num_running_reqs",
			"llamacpp:requests_processing",
			"tgi_batch_current_size":
			m.RequestsRunning += val
			m.HasRequestsRunning = true

		// Queued / waiting requests
		case "vllm:num_requests_waiting",
			"sglang:num_queue_reqs",
			"llamacpp:requests_deferred",
			"tgi_queue_size":
			m.RequestsWaiting += val
			m.HasRequestsWaiting = true

		// Cumulative generated output tokens
		case "vllm:generation_tokens_total",
			"sglang:generation_tokens_total",
			"llamacpp:tokens_predicted_total",
			"tgi_request_generated_tokens_sum":
			m.GenTokensTotal += val
			m.HasGenTokens = true

		// Cumulative input prompt tokens
		case "vllm:prompt_tokens_total",
			"sglang:prompt_tokens_total",
			"llamacpp:prompt_tokens_total",
			"tgi_request_input_length_sum":
			m.PromptTokensTotal += val
			m.HasPromptTokens = true
		}
	}

	if kvCount > 0 {
		m.KVCacheRatio = kvSum / float64(kvCount)
	}
	return m
}

// ParseOllamaPS parses Ollama GET /api/ps JSON response to extract running model count & VRAM bytes.
func ParseOllamaPS(raw []byte) (runningCount int, vramBytes float64, ok bool) {
	var resp struct {
		Models []struct {
			Name     string  `json:"name"`
			Size     float64 `json:"size"`
			SizeVRAM float64 `json:"size_vram"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return 0, 0, false
	}
	for _, mod := range resp.Models {
		vramBytes += mod.SizeVRAM
	}
	return len(resp.Models), vramBytes, true
}

func parsePromLine(line string) (string, float64, bool) {
	// Formats:
	// metric_name{label="val"} 123.45 [timestamp]
	// metric_name 123.45 [timestamp]
	var metricName string
	var rest string

	if braceIdx := strings.IndexByte(line, '{'); braceIdx > 0 {
		// Find closing brace outside quoted label values
		inQuote := false
		escaped := false
		closeIdx := -1
		for i := braceIdx + 1; i < len(line); i++ {
			ch := line[i]
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' && inQuote {
				escaped = true
				continue
			}
			if ch == '"' {
				inQuote = !inQuote
				continue
			}
			if ch == '}' && !inQuote {
				closeIdx = i
				break
			}
		}
		if closeIdx < 0 {
			return "", 0, false
		}
		metricName = strings.TrimSpace(line[:braceIdx])
		rest = strings.TrimSpace(line[closeIdx+1:])
	} else {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return "", 0, false
		}
		metricName = fields[0]
		rest = fields[1]
	}

	valFields := strings.Fields(rest)
	if len(valFields) == 0 {
		return "", 0, false
	}
	v, err := strconv.ParseFloat(valFields[0], 64)
	if err != nil {
		return "", 0, false
	}
	return metricName, v, true
}
