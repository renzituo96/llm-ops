package collector

import (
	"context"
	"log/slog"
	"time"

	"llm-ops/internal/config"
	"llm-ops/internal/dockerapi"
	"llm-ops/internal/metrics"
)

// DockerCollector collects lightweight container health & memory metrics ONLY for configured LLM targets.
// This replaces heavyweight cAdvisor and saves hundreds of MB of host memory.
type DockerCollector struct {
	client *dockerapi.Client
	reg    *metrics.Registry
	logger *slog.Logger
}

// NewDockerCollector initializes a targeted Docker metrics collector.
func NewDockerCollector(client *dockerapi.Client, reg *metrics.Registry, logger *slog.Logger) *DockerCollector {
	return &DockerCollector{
		client: client,
		reg:    reg,
		logger: logger,
	}
}

// CollectTargets samples inspect + one-shot memory stats for all Docker-backed LLM targets.
func (d *DockerCollector) CollectTargets(ctx context.Context, targets []config.TargetConfig) {
	if d.client == nil || !d.client.Available() {
		return
	}
	for _, t := range targets {
		container := t.Heal.DockerContainer
		if container == "" {
			continue
		}
		labels := map[string]string{
			"target":    t.Name,
			"container": container,
		}

		inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := d.client.InspectContainer(inspectCtx, container)
		cancel()
		if err != nil {
			d.reg.SetGauge("llm_guard_container_running", "Whether the LLM Docker container is running (1=yes, 0=no).", labels, 0)
			if d.logger != nil {
				d.logger.Debug("docker inspect target failed", "target", t.Name, "container", container, "err", err)
			}
			continue
		}

		running := 0.0
		if info.State.Running {
			running = 1.0
		}
		oomKilled := 0.0
		if info.State.OOMKilled {
			oomKilled = 1.0
		}
		d.reg.SetGauge("llm_guard_container_running", "Whether the LLM Docker container is running (1=yes, 0=no).", labels, running)
		d.reg.SetGauge("llm_guard_container_oom_killed", "Whether the LLM container last exited due to OOMKilled (1=yes, 0=no).", labels, oomKilled)
		d.reg.SetGauge("llm_guard_container_restart_count", "Docker Engine reported restart count for the LLM container.", labels, float64(info.RestartCount))

		if info.State.Running {
			statsCtx, sCancel := context.WithTimeout(ctx, 5*time.Second)
			stats, sErr := d.client.ContainerMemoryStats(statsCtx, container)
			sCancel()
			if sErr == nil && stats != nil {
				memUsed := float64(stats.WorkingSetMemory())
				memLimit := float64(stats.MemoryStats.Limit)
				d.reg.SetGauge("llm_guard_container_memory_bytes", "Working-set RAM usage of the LLM container in bytes.", labels, memUsed)
				d.reg.SetGauge("llm_guard_container_memory_limit_bytes", "Configured RAM limit of the LLM container in bytes.", labels, memLimit)
				if memLimit > 0 {
					d.reg.SetGauge("llm_guard_container_memory_ratio", "Ratio of container working-set RAM to memory limit (0-1).", labels, memUsed/memLimit)
				}
			}
		}
	}
}
