package healer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"llm-ops/internal/config"
	"llm-ops/internal/metrics"
)

func TestHealer_ThresholdCooldownCircuitBreakerAndSnapshot(t *testing.T) {
	tmpDir := t.TempDir()
	reg := metrics.NewRegistry()
	h := NewHealer(tmpDir, 5, nil, nil, nil, reg, nil)

	target := config.TargetConfig{
		Name:    "test-llm",
		BaseURL: "http://127.0.0.1:18000",
		Heal: config.HealConfig{
			Enabled:          true,
			Type:             "command",
			RestartCommand:   "echo healed",
			FailureThreshold: 2,
			Cooldown:         "50ms",
			MaxRestarts:      2,
			RestartWindow:    "5m",
			SnapshotLines:    50,
		},
	}

	ctx := context.Background()

	// 1st failure: below threshold -> no restart
	h.OnProbeResult(ctx, target, "l2", false, "timeout 1")
	time.Sleep(40 * time.Millisecond)
	if got := len(h.Incidents()); got != 0 {
		t.Fatalf("expected 0 incidents before threshold, got %d", got)
	}

	// 2nd failure: hits threshold -> 1st restart
	h.OnProbeResult(ctx, target, "l2", false, "timeout 2")
	waitForIncidents(t, h, 1)

	// Wait past cooldown, trigger 2nd restart
	time.Sleep(80 * time.Millisecond)
	h.OnProbeResult(ctx, target, "l2", false, "timeout 3")
	h.OnProbeResult(ctx, target, "l2", false, "timeout 4")
	waitForIncidents(t, h, 2)

	// Verify snapshot file was created on disk
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("read incident dir failed: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("expected at least 2 incident snapshot files in %s, got %d", filepath.Base(tmpDir), len(entries))
	}

	// Wait past cooldown, trigger 3rd failure threshold -> should trip circuit breaker instead of restarting
	time.Sleep(80 * time.Millisecond)
	h.OnProbeResult(ctx, target, "l2", false, "timeout 5")
	h.OnProbeResult(ctx, target, "l2", false, "timeout 6")

	if !h.IsCircuitOpen(target.Name) {
		t.Fatalf("expected circuit breaker to trip after reaching max_restarts=2")
	}

	// Healthy probes on both layers should reset circuit breaker
	h.OnProbeResult(ctx, target, "l1", true, "")
	h.OnProbeResult(ctx, target, "l2", true, "")
	if h.IsCircuitOpen(target.Name) {
		t.Fatalf("expected circuit breaker to reset after healthy L1+L2 probes")
	}
}

func TestHealer_L1HealthyDoesNotResetL2DeadlockFailures(t *testing.T) {
	tmpDir := t.TempDir()
	h := NewHealer(tmpDir, 5, nil, nil, nil, metrics.NewRegistry(), nil)
	target := config.TargetConfig{
		Name:    "deadlocked-llm",
		BaseURL: "http://127.0.0.1:18082",
		Heal: config.HealConfig{
			Enabled:          true,
			Type:             "command",
			RestartCommand:   "echo recovered",
			FailureThreshold: 3,
			Cooldown:         "10ms",
			MaxRestarts:      3,
			RestartWindow:    "5m",
			SnapshotLines:    20,
		},
	}

	ctx := context.Background()
	// Interleave healthy L1 /health probes between L2 inference timeouts (the exact silent deadlock pattern!)
	h.OnProbeResult(ctx, target, "l2", false, "L2 timeout 1")
	h.OnProbeResult(ctx, target, "l1", true, "")
	h.OnProbeResult(ctx, target, "l1", true, "")
	h.OnProbeResult(ctx, target, "l2", false, "L2 timeout 2")
	h.OnProbeResult(ctx, target, "l1", true, "")
	h.OnProbeResult(ctx, target, "l2", false, "L2 timeout 3")

	waitForIncidents(t, h, 1)
	if inc := h.Incidents()[0]; inc.Layer != "l2" || inc.Action != "restarted" {
		t.Fatalf("expected L2 deadlock self-heal restart, got %+v", inc)
	}
}

func waitForIncidents(t *testing.T, h *Healer, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(h.Incidents()) >= want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d incidents, got %d", want, len(h.Incidents()))
}
