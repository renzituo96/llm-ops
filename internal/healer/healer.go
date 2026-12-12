package healer

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"llm-ops/internal/collector"
	"llm-ops/internal/config"
	"llm-ops/internal/dockerapi"
	"llm-ops/internal/metrics"
	"llm-ops/internal/notify"
)

// Incident records a single auto-healing or circuit-breaker event with snapshot metadata.
type Incident struct {
	ID           string    `json:"id"`
	Timestamp    time.Time `json:"timestamp"`
	Target       string    `json:"target"`
	HealType     string    `json:"heal_type"`
	Layer        string    `json:"layer"`
	Reason       string    `json:"reason"`
	Action       string    `json:"action"` // restarted | failed | circuit_open
	SnapshotPath string    `json:"snapshot_path,omitempty"`
	Error        string    `json:"error,omitempty"`
}

type targetHealState struct {
	l1Failures        int
	l2Failures        int
	lastRestart       time.Time
	restartTimestamps []time.Time
	circuitOpen       bool
	inFlight          bool
}

// Healer evaluates probe failures and performs safe, rate-limited auto-recovery with incident snapshots.
type Healer struct {
	incidentDir      string
	maxIncidentFiles int
	docker           *dockerapi.Client
	gpu              *collector.GPUCollector
	dispatcher       *notify.Dispatcher
	reg              *metrics.Registry
	logger           *slog.Logger

	mu        sync.Mutex
	states    map[string]*targetHealState
	incidents []Incident
}

// NewHealer creates a self-healing coordinator.
func NewHealer(
	incidentDir string,
	maxIncidentFiles int,
	docker *dockerapi.Client,
	gpu *collector.GPUCollector,
	dispatcher *notify.Dispatcher,
	reg *metrics.Registry,
	logger *slog.Logger,
) *Healer {
	if incidentDir == "" {
		incidentDir = "./incidents"
	}
	if maxIncidentFiles <= 0 {
		maxIncidentFiles = 50
	}
	return &Healer{
		incidentDir:      incidentDir,
		maxIncidentFiles: maxIncidentFiles,
		docker:           docker,
		gpu:              gpu,
		dispatcher:       dispatcher,
		reg:              reg,
		logger:           logger,
		states:           make(map[string]*targetHealState),
	}
}

// OnProbeResult processes each L1/L2 probe outcome and triggers self-healing when thresholds are breached.
func (h *Healer) OnProbeResult(ctx context.Context, target config.TargetConfig, layer string, healthy bool, reason string) {
	labels := map[string]string{"target": target.Name}

	h.mu.Lock()
	st, ok := h.states[target.Name]
	if !ok {
		st = &targetHealState{}
		h.states[target.Name] = st
	}

	if healthy {
		if layer == "l2" {
			st.l2Failures = 0
		} else {
			st.l1Failures = 0
		}
		maxFailures := maxInt(st.l1Failures, st.l2Failures)
		wasCircuitOpen := st.circuitOpen
		fullyHealthy := st.l1Failures == 0 && st.l2Failures == 0
		if fullyHealthy {
			st.circuitOpen = false
		}
		h.mu.Unlock()

		h.reg.SetGauge("llm_guard_target_consecutive_failures", "Consecutive failed probes for this LLM target.", labels, float64(maxFailures))
		if fullyHealthy {
			h.reg.SetGauge("llm_guard_circuit_breaker_open", "Whether auto-healing circuit breaker is tripped (1=open/stopped, 0=closed).", labels, 0)
		}

		if wasCircuitOpen && fullyHealthy && h.dispatcher != nil {
			go h.dispatcher.Send(context.Background(), notify.Event{
				Title:    fmt.Sprintf("目标恢复正常：%s", target.Name),
				Severity: "resolved",
				Status:   "resolved",
				Target:   target.Name,
				Summary:  fmt.Sprintf("大模型 %s 已恢复响应，自愈熔断器自动重置。", target.Name),
			})
		}
		return
	}

	var layerFailures int
	if layer == "l2" {
		st.l2Failures++
		layerFailures = st.l2Failures
	} else {
		st.l1Failures++
		layerFailures = st.l1Failures
	}
	maxFailures := maxInt(st.l1Failures, st.l2Failures)
	h.reg.SetGauge("llm_guard_target_consecutive_failures", "Consecutive failed probes for this LLM target.", labels, float64(maxFailures))

	if !target.Heal.Enabled || target.Heal.Type == "none" {
		h.mu.Unlock()
		return
	}
	if layerFailures < target.Heal.FailureThreshold {
		h.mu.Unlock()
		return
	}
	if st.inFlight {
		h.mu.Unlock()
		return
	}

	now := time.Now()
	cooldown := config.ParseDurationOr(target.Heal.Cooldown, 2*time.Minute)
	if !st.lastRestart.IsZero() && now.Sub(st.lastRestart) < cooldown {
		h.mu.Unlock()
		return
	}

	window := config.ParseDurationOr(target.Heal.RestartWindow, 15*time.Minute)
	st.restartTimestamps = pruneOldTimestamps(st.restartTimestamps, now.Add(-window))

	if len(st.restartTimestamps) >= target.Heal.MaxRestarts {
		alreadyOpen := st.circuitOpen
		st.circuitOpen = true
		h.mu.Unlock()

		h.reg.SetGauge("llm_guard_circuit_breaker_open", "Whether auto-healing circuit breaker is tripped (1=open/stopped, 0=closed).", labels, 1)
		if !alreadyOpen {
			inc := Incident{
				ID:        fmt.Sprintf("%d-%s", now.Unix(), sanitizeFilename(target.Name)),
				Timestamp: now,
				Target:    target.Name,
				HealType:  target.Heal.Type,
				Layer:     layer,
				Reason:    reason,
				Action:    "circuit_open",
				Error:     fmt.Sprintf("reached max_restarts (%d) within %s", target.Heal.MaxRestarts, target.Heal.RestartWindow),
			}
			h.recordIncident(inc)
			if h.logger != nil {
				h.logger.Error("auto-heal circuit breaker tripped",
					"target", target.Name,
					"max_restarts", target.Heal.MaxRestarts,
					"window", target.Heal.RestartWindow,
				)
			}
			if h.dispatcher != nil {
				go h.dispatcher.Send(context.Background(), notify.Event{
					Title:    fmt.Sprintf("【P0 熔断告警】停止自动重启：%s", target.Name),
					Severity: "critical",
					Status:   "firing",
					Target:   target.Name,
					Summary:  fmt.Sprintf("模型 %s 在 %s 内已触发 %d 次重启仍不可用，为防止无限重启拖垮宿主机，已触发熔断！请立即人工介入。", target.Name, target.Heal.RestartWindow, target.Heal.MaxRestarts),
					Details:  fmt.Sprintf("最近错误 (%s): %s\n地址: %s", strings.ToUpper(layer), reason, target.BaseURL),
				})
			}
		}
		return
	}

	// Mark in-flight and execute recovery asynchronously so prober loop is never blocked.
	st.inFlight = true
	st.lastRestart = now
	st.restartTimestamps = append(st.restartTimestamps, now)
	st.l1Failures = 0
	st.l2Failures = 0
	h.mu.Unlock()

	go h.executeHeal(ctx, target, layer, reason)
}

func (h *Healer) executeHeal(parentCtx context.Context, target config.TargetConfig, layer, reason string) {
	defer func() {
		h.mu.Lock()
		if st, ok := h.states[target.Name]; ok {
			st.inFlight = false
		}
		h.mu.Unlock()
	}()

	labels := map[string]string{
		"target":    target.Name,
		"heal_type": target.Heal.Type,
	}
	h.reg.IncCounter("llm_guard_heal_attempts_total", "Total number of auto-heal recovery attempts.", labels, 1)

	if h.logger != nil {
		h.logger.Warn("triggering self-healing recovery",
			"target", target.Name,
			"heal_type", target.Heal.Type,
			"layer", layer,
			"reason", reason,
		)
	}

	healCtx, cancel := context.WithTimeout(parentCtx, 90*time.Second)
	defer cancel()

	// Step 1: Capture pre-restart diagnostic snapshot (logs + nvidia-smi)
	snapshotPath := h.captureSnapshot(healCtx, target, layer, reason)

	// Step 2: Execute recovery command / Docker API / Systemd restart
	var err error
	switch target.Heal.Type {
	case "docker":
		if h.docker == nil || !h.docker.Available() {
			err = fmt.Errorf("docker socket not available")
		} else {
			err = h.docker.RestartContainer(healCtx, target.Heal.DockerContainer, 15)
		}
	case "systemd":
		err = restartSystemdService(healCtx, target.Heal.SystemdService)
	case "command":
		err = runCustomRestartCommand(healCtx, target.Heal.RestartCommand)
	default:
		err = fmt.Errorf("unsupported heal type %q", target.Heal.Type)
	}

	inc := Incident{
		ID:           fmt.Sprintf("%d-%s", time.Now().Unix(), sanitizeFilename(target.Name)),
		Timestamp:    time.Now(),
		Target:       target.Name,
		HealType:     target.Heal.Type,
		Layer:        layer,
		Reason:       reason,
		SnapshotPath: snapshotPath,
	}

	if err != nil {
		inc.Action = "failed"
		inc.Error = err.Error()
		h.reg.IncCounter("llm_guard_heal_failures_total", "Total number of failed auto-heal attempts.", labels, 1)
		if h.logger != nil {
			h.logger.Error("self-healing recovery failed", "target", target.Name, "err", err, "snapshot", snapshotPath)
		}
		if h.dispatcher != nil {
			h.dispatcher.Send(context.Background(), notify.Event{
				Title:    fmt.Sprintf("自动自愈失败：%s", target.Name),
				Severity: "critical",
				Status:   "failed",
				Target:   target.Name,
				Summary:  fmt.Sprintf("尝试通过 %s 重启模型 %s 失败：%v", target.Heal.Type, target.Name, err),
				Details:  fmt.Sprintf("故障原因 (%s): %s\n现场快照: %s", strings.ToUpper(layer), reason, snapshotPath),
			})
		}
	} else {
		inc.Action = "restarted"
		h.reg.IncCounter("llm_guard_heal_success_total", "Total number of successful auto-heal restarts.", labels, 1)
		if h.logger != nil {
			h.logger.Info("self-healing restart executed", "target", target.Name, "heal_type", target.Heal.Type, "snapshot", snapshotPath)
		}
		if h.dispatcher != nil {
			h.dispatcher.Send(context.Background(), notify.Event{
				Title:    fmt.Sprintf("已自动重启恢复：%s", target.Name),
				Severity: "warning",
				Status:   "healed",
				Target:   target.Name,
				Summary:  fmt.Sprintf("检测到模型 %s 异常，已通过 %s 自动执行重启（冷却期 %s）。", target.Name, target.Heal.Type, target.Heal.Cooldown),
				Details:  fmt.Sprintf("触发原因 (%s): %s\n故障现场快照: %s", strings.ToUpper(layer), reason, snapshotPath),
			})
		}
	}

	h.recordIncident(inc)
}

func (h *Healer) captureSnapshot(ctx context.Context, target config.TargetConfig, layer, reason string) string {
	if err := os.MkdirAll(h.incidentDir, 0o755); err != nil {
		return ""
	}
	fileName := fmt.Sprintf("%s_%s.log", time.Now().Format("20060102-150405.000"), sanitizeFilename(target.Name))
	fullPath := filepath.Join(h.incidentDir, fileName)

	var sb strings.Builder
	sb.WriteString("================================================================\n")
	sb.WriteString("LLM-Ops Incident Snapshot (Pre-Restart Forensics)\n")
	sb.WriteString("================================================================\n")
	sb.WriteString(fmt.Sprintf("Timestamp : %s\n", time.Now().Format(time.RFC3339)))
	sb.WriteString(fmt.Sprintf("Target    : %s\n", target.Name))
	sb.WriteString(fmt.Sprintf("BaseURL   : %s\n", target.BaseURL))
	sb.WriteString(fmt.Sprintf("HealType  : %s\n", target.Heal.Type))
	sb.WriteString(fmt.Sprintf("ProbeLayer: %s\n", layer))
	sb.WriteString(fmt.Sprintf("Reason    : %s\n\n", reason))

	sb.WriteString("--- [1/2] GPU Status (nvidia-smi / rocm-smi) ---\n")
	if h.gpu != nil {
		sb.WriteString(h.gpu.Snapshot(ctx))
	} else {
		sb.WriteString("(GPU collector disabled)\n")
	}
	sb.WriteString("\n")

	sb.WriteString(fmt.Sprintf("--- [2/2] Service Logs (last %d lines) ---\n", target.Heal.SnapshotLines))
	switch target.Heal.Type {
	case "docker":
		if h.docker != nil && h.docker.Available() && target.Heal.DockerContainer != "" {
			logs, err := h.docker.ContainerLogs(ctx, target.Heal.DockerContainer, target.Heal.SnapshotLines)
			if err != nil {
				sb.WriteString(fmt.Sprintf("(failed to fetch docker logs: %v)\n", err))
			} else {
				sb.WriteString(logs)
			}
		} else {
			sb.WriteString("(docker socket unavailable)\n")
		}
	case "systemd":
		if target.Heal.SystemdService != "" {
			logs := fetchJournalctlLogs(ctx, target.Heal.SystemdService, target.Heal.SnapshotLines)
			sb.WriteString(logs)
		}
	default:
		sb.WriteString("(custom command target - no managed log driver)\n")
	}

	if err := os.WriteFile(fullPath, []byte(sb.String()), 0o644); err != nil {
		return ""
	}
	h.rotateSnapshots()
	return fullPath
}

func (h *Healer) rotateSnapshots() {
	entries, err := os.ReadDir(h.incidentDir)
	if err != nil || len(entries) <= h.maxIncidentFiles {
		return
	}
	var logFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".log") {
			logFiles = append(logFiles, e.Name())
		}
	}
	if len(logFiles) <= h.maxIncidentFiles {
		return
	}
	sort.Strings(logFiles)
	toDelete := len(logFiles) - h.maxIncidentFiles
	for i := 0; i < toDelete; i++ {
		_ = os.Remove(filepath.Join(h.incidentDir, logFiles[i]))
	}
}

func (h *Healer) recordIncident(inc Incident) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.incidents = append(h.incidents, inc)
	if len(h.incidents) > 100 {
		h.incidents = h.incidents[len(h.incidents)-100:]
	}
}

// Incidents returns the most recent healing incidents (newest first).
func (h *Healer) Incidents() []Incident {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Incident, len(h.incidents))
	for i := range h.incidents {
		out[len(h.incidents)-1-i] = h.incidents[i]
	}
	return out
}

// IsCircuitOpen returns whether a target's auto-heal circuit breaker is currently open.
func (h *Healer) IsCircuitOpen(targetName string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if st, ok := h.states[targetName]; ok {
		return st.circuitOpen
	}
	return false
}

func restartSystemdService(ctx context.Context, unit string) error {
	// Direct host systemctl first; if inside privileged container with pid:host, fall back to nsenter.
	if _, err := exec.LookPath("systemctl"); err == nil {
		cmd := exec.CommandContext(ctx, "systemctl", "restart", unit)
		if out, err := cmd.CombinedOutput(); err == nil {
			return nil
		} else if _, nsErr := exec.LookPath("nsenter"); nsErr != nil {
			return fmt.Errorf("systemctl restart %s failed: %w (%s)", unit, err, strings.TrimSpace(string(out)))
		}
	}
	if _, err := exec.LookPath("nsenter"); err == nil {
		cmd := exec.CommandContext(ctx, "nsenter", "-t", "1", "-m", "-u", "-i", "-n", "systemctl", "restart", unit)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("nsenter systemctl restart %s failed: %w (%s)", unit, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return fmt.Errorf("neither systemctl nor nsenter is available to restart systemd service %q", unit)
}

func fetchJournalctlLogs(ctx context.Context, unit string, lines int) string {
	n := fmt.Sprintf("%d", lines)
	if _, err := exec.LookPath("journalctl"); err == nil {
		cmd := exec.CommandContext(ctx, "journalctl", "-u", unit, "-n", n, "--no-pager")
		if out, err := cmd.CombinedOutput(); err == nil {
			return string(out)
		}
	}
	if _, err := exec.LookPath("nsenter"); err == nil {
		cmd := exec.CommandContext(ctx, "nsenter", "-t", "1", "-m", "-u", "-i", "-n", "journalctl", "-u", unit, "-n", n, "--no-pager")
		if out, err := cmd.CombinedOutput(); err == nil {
			return string(out)
		}
	}
	return "(journalctl unavailable in current execution context)\n"
}

func runCustomRestartCommand(ctx context.Context, command string) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("command failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func pruneOldTimestamps(list []time.Time, cutoff time.Time) []time.Time {
	var kept []time.Time
	for _, ts := range list {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

func sanitizeFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "target"
	}
	return b.String()
}
