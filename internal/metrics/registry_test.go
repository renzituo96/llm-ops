package metrics

import (
	"bytes"
	"strings"
	"testing"
)

func TestRegistryPrometheusOutput(t *testing.T) {
	reg := NewRegistry()
	reg.SetGauge("llm_guard_target_up", "Target health status", map[string]string{
		"target": "qwen-72b",
		"engine": "vllm",
	}, 1)
	reg.IncCounter("llm_guard_heal_attempts_total", "Auto-heal attempts", map[string]string{
		"target": `node-"1"`,
	}, 2)
	reg.IncCounter("llm_guard_heal_attempts_total", "Auto-heal attempts", map[string]string{
		"target": `node-"1"`,
	}, 1)

	var buf bytes.Buffer
	if err := reg.WritePrometheus(&buf); err != nil {
		t.Fatalf("WritePrometheus failed: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "# TYPE llm_guard_target_up gauge") {
		t.Fatalf("missing gauge TYPE header:\n%s", out)
	}
	if !strings.Contains(out, `llm_guard_target_up{engine="vllm",target="qwen-72b"} 1`) {
		t.Fatalf("missing sorted label gauge sample:\n%s", out)
	}
	if !strings.Contains(out, `llm_guard_heal_attempts_total{target="node-\"1\""} 3`) {
		t.Fatalf("missing escaped counter sample:\n%s", out)
	}
}
