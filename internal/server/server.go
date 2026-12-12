package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"llm-ops/internal/collector"
	"llm-ops/internal/config"
	"llm-ops/internal/dockerapi"
	"llm-ops/internal/healer"
	"llm-ops/internal/metrics"
	"llm-ops/internal/notify"
	"llm-ops/internal/probe"
)

// Server orchestrates probing, GPU/container collection, self-healing, Prometheus metrics,
// HTTP Service Discovery (for custom-port native engine metrics), and multi-channel alerting.
type Server struct {
	configPath string
	version    string
	logger     *slog.Logger
	reg        *metrics.Registry
	startedAt  time.Time

	mu          sync.RWMutex
	cfg         *config.Config
	probers     []*probe.TargetProber
	gpu         *collector.GPUCollector
	docker      *dockerapi.Client
	dockerCol   *collector.DockerCollector
	healer      *healer.Healer
	dispatcher  *notify.Dispatcher
	loopCancel  context.CancelFunc
	loopWG      sync.WaitGroup
}

// New creates an initialized Server from the given config path.
func New(configPath, version string, logger *slog.Logger) (*Server, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	s := &Server{
		configPath: configPath,
		version:    version,
		logger:     logger,
		reg:        metrics.NewRegistry(),
		startedAt:  time.Now(),
	}
	s.applyConfig(cfg, s.reg)
	return s, nil
}

func (s *Server) applyConfig(cfg *config.Config, reg *metrics.Registry) {
	reg.SetGauge("llm_guard_up", "Whether llm-guard itself is running (1=up).", nil, 1)
	reg.SetGauge("llm_guard_info", "Build and version metadata for llm-guard.", map[string]string{"version": s.version}, 1)
	reg.SetGauge("llm_guard_targets_configured", "Number of configured LLM inference targets.", nil, float64(len(cfg.Targets)))

	dockerClient := dockerapi.NewClient(cfg.Collector.DockerSocket)
	gpuCol := collector.NewGPUCollector(reg, s.logger)
	dockerCol := collector.NewDockerCollector(dockerClient, reg, s.logger)
	dispatcher := notify.NewDispatcher(cfg.Notify, s.logger)
	healMgr := healer.NewHealer(
		cfg.Server.IncidentDir,
		cfg.Server.MaxIncidentFiles,
		dockerClient,
		gpuCol,
		dispatcher,
		reg,
		s.logger,
	)

	probers := make([]*probe.TargetProber, 0, len(cfg.Targets))
	for _, t := range cfg.Targets {
		prober := probe.NewTargetProber(t, reg, s.logger, func(target config.TargetConfig, layer string, healthy bool, reason string) {
			healMgr.OnProbeResult(context.Background(), target, layer, healthy, reason)
		})
		probers = append(probers, prober)
	}

	s.mu.Lock()
	s.reg = reg
	s.cfg = cfg
	s.docker = dockerClient
	s.gpu = gpuCol
	s.dockerCol = dockerCol
	s.dispatcher = dispatcher
	s.healer = healMgr
	s.probers = probers
	s.mu.Unlock()
}

// StartBackgroundWorkers launches target probers, GPU collector, and Docker collector loops.
func (s *Server) StartBackgroundWorkers(parentCtx context.Context) {
	s.mu.Lock()
	if s.loopCancel != nil {
		s.loopCancel()
	}
	loopCtx, cancel := context.WithCancel(parentCtx)
	s.loopCancel = cancel
	cfg := s.cfg
	probers := s.probers
	gpuCol := s.gpu
	dockerCol := s.dockerCol
	s.mu.Unlock()

	for _, p := range probers {
		tp := p
		s.loopWG.Add(1)
		go func() {
			defer s.loopWG.Done()
			tp.Run(loopCtx)
		}()
	}

	if cfg.Collector.GPUEnabled && gpuCol != nil {
		interval := config.ParseDurationOr(cfg.Collector.GPUInterval, 15*time.Second)
		s.loopWG.Add(1)
		go func() {
			defer s.loopWG.Done()
			gpuCol.CollectOnce(loopCtx)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-loopCtx.Done():
					return
				case <-ticker.C:
					gpuCol.CollectOnce(loopCtx)
				}
			}
		}()
	}

	if cfg.Collector.DockerEnabled && dockerCol != nil {
		interval := config.ParseDurationOr(cfg.Collector.DockerInterval, 15*time.Second)
		targets := cfg.Targets
		s.loopWG.Add(1)
		go func() {
			defer s.loopWG.Done()
			dockerCol.CollectTargets(loopCtx, targets)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-loopCtx.Done():
					return
				case <-ticker.C:
					dockerCol.CollectTargets(loopCtx, targets)
				}
			}
		}()
	}
}

// StopBackgroundWorkers stops all probing and collection goroutines cleanly.
func (s *Server) StopBackgroundWorkers() {
	s.mu.Lock()
	cancel := s.loopCancel
	s.loopCancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.loopWG.Wait()
}

// Reload reloads config.yaml from disk and restarts background workers without downtime.
func (s *Server) Reload(parentCtx context.Context) error {
	newCfg, err := config.Load(s.configPath)
	if err != nil {
		return err
	}
	s.StopBackgroundWorkers()
	s.applyConfig(newCfg, metrics.NewRegistry())
	s.StartBackgroundWorkers(parentCtx)
	if s.logger != nil {
		s.logger.Info("configuration reloaded successfully", "targets", len(newCfg.Targets))
	}
	return nil
}

// ListenAddress returns the configured HTTP bind address.
func (s *Server) ListenAddress() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Server.Listen
}

// Handler returns the HTTP router for metrics, API, Prometheus SD, and Alertmanager webhooks.
func (s *Server) Handler(parentCtx context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) {
		s.mu.RLock()
		reg := s.reg
		s.mu.RUnlock()
		reg.Handler().ServeHTTP(w, r)
	})
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/api/v1/status", s.handleStatus)
	mux.HandleFunc("/api/v1/incidents", s.handleIncidents)
	mux.HandleFunc("/api/v1/sd/targets", s.handlePrometheusSD)
	mux.HandleFunc("/api/v1/alertmanager/webhook", s.handleAlertmanagerWebhook)
	mux.HandleFunc("/api/v1/notify/test", s.handleNotifyTest)
	mux.HandleFunc("/api/v1/reload", func(w http.ResponseWriter, r *http.Request) {
		s.handleReload(parentCtx, w, r)
	})
	return mux
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"version":        s.version,
		"uptime_seconds": int(time.Since(s.startedAt).Seconds()),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	probers := s.probers
	gpuCol := s.gpu
	healMgr := s.healer
	disp := s.dispatcher
	s.mu.RUnlock()

	type targetView struct {
		probe.TargetStatus
		CircuitBreakerOpen bool   `json:"circuit_breaker_open"`
		HealEnabled        bool   `json:"heal_enabled"`
		HealType           string `json:"heal_type"`
	}

	targets := make([]targetView, 0, len(probers))
	for _, p := range probers {
		st := p.Status()
		cfg := p.Config()
		targets = append(targets, targetView{
			TargetStatus:       st,
			CircuitBreakerOpen: healMgr.IsCircuitOpen(cfg.Name),
			HealEnabled:        cfg.Heal.Enabled,
			HealType:           cfg.Heal.Type,
		})
	}

	gpuAvail, gpus, gpuErr := gpuCol.Status()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          s.version,
		"uptime_seconds":   int(time.Since(s.startedAt).Seconds()),
		"targets":          targets,
		"gpu_available":    gpuAvail,
		"gpu_error":        gpuErr,
		"gpus":             gpus,
		"notify_channels":  disp.EnabledChannels(),
		"recent_incidents": len(healMgr.Incidents()),
	})
}

func (s *Server) handleIncidents(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	healMgr := s.healer
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"incidents": healMgr.Incidents(),
	})
}

// handlePrometheusSD exposes configured custom-port native engine /metrics endpoints
// in Prometheus http_sd_configs JSON format, eliminating hardcoded ports in prometheus.yml.
func (s *Server) handlePrometheusSD(w http.ResponseWriter, _ *http.Request) {
	s.mu.RLock()
	probers := s.probers
	s.mu.RUnlock()

	type sdGroup struct {
		Targets []string          `json:"targets"`
		Labels  map[string]string `json:"labels"`
	}

	groups := make([]sdGroup, 0, len(probers))
	for _, p := range probers {
		st := p.Status()
		rawURL := st.MetricsURL
		if rawURL == "" || !st.MetricsScrapable {
			continue
		}
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" {
			continue
		}
		// In Docker bridge mode (LLM_OPS_PROM_SD_HOST=host.docker.internal), rewrite localhost so Prometheus container reaches host ports.
		// In Native mode (unset), keep 127.0.0.1:<port> directly!
		host := u.Host
		if rewriteHost := strings.TrimSpace(os.Getenv("LLM_OPS_PROM_SD_HOST")); rewriteHost != "" {
			hostname := u.Hostname()
			if hostname == "127.0.0.1" || hostname == "localhost" || hostname == "::1" {
				if port := u.Port(); port != "" {
					host = rewriteHost + ":" + port
				} else {
					host = rewriteHost
				}
			}
		}
		metricsPath := u.Path
		if metricsPath == "" {
			metricsPath = "/metrics"
		}
		scheme := u.Scheme
		if scheme == "" {
			scheme = "http"
		}
		groups = append(groups, sdGroup{
			Targets: []string{host},
			Labels: map[string]string{
				"target":           st.Name,
				"engine":           st.Engine,
				"__metrics_path__": metricsPath,
				"__scheme__":       scheme,
			},
		})
	}
	writeJSON(w, http.StatusOK, groups)
}

func (s *Server) handleAlertmanagerWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var payload notify.AlertmanagerPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid alertmanager payload: " + err.Error()})
		return
	}

	s.mu.RLock()
	disp := s.dispatcher
	s.mu.RUnlock()

	ev := notify.FormatAlertmanagerEvent(payload)
	results := disp.Send(r.Context(), ev)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "dispatched",
		"channels": results,
	})
}

func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST or GET required"})
		return
	}
	s.mu.RLock()
	disp := s.dispatcher
	s.mu.RUnlock()

	channels := disp.EnabledChannels()
	if len(channels) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "skipped",
			"message": "no notification channels are enabled in config.yaml",
		})
		return
	}

	results := disp.Send(r.Context(), notify.Event{
		Title:     "连通性测试通知",
		Severity:  "info",
		Status:    "test",
		Summary:   "LLM-Ops 告警通道测试成功，大模型监控与自愈守护已就绪。",
		Details:   fmt.Sprintf("已启用通道: %s", strings.Join(channels, ", ")),
		Timestamp: time.Now(),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "sent",
		"channels": results,
	})
}

func (s *Server) handleReload(parentCtx context.Context, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	if err := s.Reload(parentCtx); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reloaded"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
