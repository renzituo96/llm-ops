package collector

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-ops/internal/metrics"
)

// GPUInfo represents one sampled GPU device (supports both NVIDIA CUDA and AMD ROCm).
type GPUInfo struct {
	Index          string  `json:"index"`
	Vendor         string  `json:"vendor"` // nvidia | amd
	Name           string  `json:"name"`
	UUID           string  `json:"uuid"`
	UtilGPU        float64 `json:"util_gpu_percent"`
	UtilMem        float64 `json:"util_mem_percent"`
	MemUsedMiB     float64 `json:"mem_used_mib"`
	MemTotalMiB    float64 `json:"mem_total_mib"`
	MemUsedRatio   float64 `json:"mem_used_ratio"`
	TemperatureC   float64 `json:"temperature_celsius"`
	PowerDrawW     float64 `json:"power_draw_watts"`
	PowerLimitW    float64 `json:"power_limit_watts"`
	FanSpeedPct    float64 `json:"fan_speed_percent"`
	ComputeProcCnt int     `json:"compute_process_count"`
}

// GPUCollector polls nvidia-smi or rocm-smi periodically with zero GPU VRAM allocation.
type GPUCollector struct {
	reg       *metrics.Registry
	logger    *slog.Logger
	nvidiaSmi string
	rocmSmi   string

	mu        sync.RWMutex
	available bool
	vendor    string
	gpus      []GPUInfo
	lastErr   string
}

// NewGPUCollector creates a lightweight multi-vendor (NVIDIA + AMD ROCm) GPU collector.
func NewGPUCollector(reg *metrics.Registry, logger *slog.Logger) *GPUCollector {
	return &GPUCollector{
		reg:       reg,
		logger:    logger,
		nvidiaSmi: findBinary("nvidia-smi", "/usr/bin/nvidia-smi", "/usr/local/nvidia/bin/nvidia-smi"),
		rocmSmi:   findBinary("rocm-smi", "/opt/rocm/bin/rocm-smi", "/usr/bin/rocm-smi"),
	}
}

func findBinary(name string, fallbacks ...string) string {
	if bin, err := exec.LookPath(name); err == nil {
		return bin
	}
	for _, p := range fallbacks {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// CollectOnce samples GPU telemetry (NVIDIA first, then AMD ROCm) and updates the Prometheus registry.
func (g *GPUCollector) CollectOnce(ctx context.Context) {
	if g.nvidiaSmi == "" {
		g.nvidiaSmi = findBinary("nvidia-smi", "/usr/bin/nvidia-smi", "/usr/local/nvidia/bin/nvidia-smi")
	}
	if g.rocmSmi == "" {
		g.rocmSmi = findBinary("rocm-smi", "/opt/rocm/bin/rocm-smi", "/usr/bin/rocm-smi")
	}

	var (
		gpus   []GPUInfo
		vendor string
		errMsg string
	)

	if g.nvidiaSmi != "" {
		if devs, err := g.collectNvidia(ctx); err == nil && len(devs) > 0 {
			gpus = devs
			vendor = "nvidia"
		} else if err != nil {
			errMsg = err.Error()
		}
	}

	if len(gpus) == 0 && g.rocmSmi != "" {
		if devs, err := g.collectROCm(ctx); err == nil && len(devs) > 0 {
			gpus = devs
			vendor = "amd"
			errMsg = ""
		} else if err != nil {
			if errMsg != "" {
				errMsg += "; "
			}
			errMsg += err.Error()
		}
	}

	if len(gpus) == 0 {
		if errMsg == "" {
			errMsg = "neither nvidia-smi nor rocm-smi found"
		}
		g.setUnavailable(errMsg)
		return
	}

	g.mu.Lock()
	g.available = true
	g.vendor = vendor
	g.gpus = gpus
	g.lastErr = ""
	g.mu.Unlock()

	g.reg.SetGauge("llm_gpu_available", "Whether GPU telemetry (NVIDIA nvidia-smi or AMD rocm-smi) is available (1=yes, 0=no).", nil, 1)
	g.reg.SetGauge("llm_gpu_count", "Total number of detected GPUs.", nil, float64(len(gpus)))

	for _, dev := range gpus {
		labels := map[string]string{
			"gpu":    dev.Index,
			"name":   dev.Name,
			"uuid":   dev.UUID,
			"vendor": dev.Vendor,
		}
		g.reg.SetGauge("llm_gpu_utilization_percent", "GPU core compute utilization percentage (0-100).", labels, dev.UtilGPU)
		g.reg.SetGauge("llm_gpu_memory_utilization_percent", "GPU memory controller utilization percentage (0-100).", labels, dev.UtilMem)
		g.reg.SetGauge("llm_gpu_memory_used_mib", "GPU VRAM currently allocated in MiB.", labels, dev.MemUsedMiB)
		g.reg.SetGauge("llm_gpu_memory_total_mib", "Total GPU VRAM capacity in MiB.", labels, dev.MemTotalMiB)
		g.reg.SetGauge("llm_gpu_memory_used_ratio", "Ratio of GPU VRAM used (0-1).", labels, dev.MemUsedRatio)
		g.reg.SetGauge("llm_gpu_temperature_celsius", "GPU core temperature in Celsius.", labels, dev.TemperatureC)
		g.reg.SetGauge("llm_gpu_power_draw_watts", "Current GPU power draw in Watts.", labels, dev.PowerDrawW)
		g.reg.SetGauge("llm_gpu_power_limit_watts", "Configured GPU power limit in Watts.", labels, dev.PowerLimitW)
		g.reg.SetGauge("llm_gpu_fan_speed_percent", "GPU fan speed percentage (0-100, -1 if unavailable).", labels, dev.FanSpeedPct)
		g.reg.SetGauge("llm_gpu_compute_processes", "Number of active GPU compute processes on this GPU.", labels, float64(dev.ComputeProcCnt))
	}
}

func (g *GPUCollector) collectNvidia(ctx context.Context) ([]GPUInfo, error) {
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		qCtx,
		g.nvidiaSmi,
		"--query-gpu=index,name,uuid,utilization.gpu,utilization.memory,memory.used,memory.total,temperature.gpu,power.draw,power.limit,fan.speed",
		"--format=csv,noheader,nounits",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("nvidia-smi: %s", msg)
	}

	gpus, err := ParseNvidiaSMICSV(stdout.String())
	if err != nil {
		return nil, err
	}

	procCounts := g.queryNvidiaComputeProcessCounts(ctx)
	for i := range gpus {
		gpus[i].ComputeProcCnt = procCounts[gpus[i].UUID]
	}
	return gpus, nil
}

func (g *GPUCollector) collectROCm(ctx context.Context) ([]GPUInfo, error) {
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		qCtx,
		g.rocmSmi,
		"--showuse",
		"--showmemuse",
		"--showmeminfo", "vram",
		"--showtemp",
		"--showpower",
		"--showmaxpower",
		"--showfan",
		"--showproductname",
		"--showuniqueid",
		"--showpids",
		"--json",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("rocm-smi: %s", msg)
	}

	return ParseRocmSMIJSON(stdout.Bytes())
}

func (g *GPUCollector) setUnavailable(reason string) {
	g.mu.Lock()
	wasAvailable := g.available
	g.available = false
	g.vendor = ""
	g.lastErr = reason
	g.gpus = nil
	g.mu.Unlock()

	g.reg.SetGauge("llm_gpu_available", "Whether GPU telemetry (NVIDIA nvidia-smi or AMD rocm-smi) is available (1=yes, 0=no).", nil, 0)
	g.reg.SetGauge("llm_gpu_count", "Total number of detected GPUs.", nil, 0)
	if wasAvailable && g.logger != nil {
		g.logger.Warn("GPU telemetry became unavailable", "reason", reason)
	}
}

func (g *GPUCollector) queryNvidiaComputeProcessCounts(ctx context.Context) map[string]int {
	counts := make(map[string]int)
	if g.nvidiaSmi == "" {
		return counts
	}
	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(qCtx, g.nvidiaSmi, "--query-compute-apps=gpu_uuid,pid", "--format=csv,noheader,nounits")
	out, err := cmd.Output()
	if err != nil {
		return counts
	}
	reader := csv.NewReader(strings.NewReader(string(out)))
	records, err := reader.ReadAll()
	if err != nil {
		return counts
	}
	for _, rec := range records {
		if len(rec) >= 1 {
			uuid := strings.TrimSpace(rec[0])
			if uuid != "" {
				counts[uuid]++
			}
		}
	}
	return counts
}

// Snapshot returns human-readable nvidia-smi or rocm-smi output for pre-restart incident logs.
func (g *GPUCollector) Snapshot(ctx context.Context) string {
	if g.nvidiaSmi == "" {
		g.nvidiaSmi = findBinary("nvidia-smi", "/usr/bin/nvidia-smi", "/usr/local/nvidia/bin/nvidia-smi")
	}
	if g.rocmSmi == "" {
		g.rocmSmi = findBinary("rocm-smi", "/opt/rocm/bin/rocm-smi", "/usr/bin/rocm-smi")
	}

	qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	if g.nvidiaSmi != "" {
		cmd := exec.CommandContext(qCtx, g.nvidiaSmi)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return string(out)
		}
	}
	if g.rocmSmi != "" {
		cmd := exec.CommandContext(qCtx, g.rocmSmi)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Sprintf("(rocm-smi failed: %v)\n%s\n", err, string(out))
		}
		return string(out)
	}
	return "(neither nvidia-smi nor rocm-smi available on this host/container)\n"
}

// Status returns the latest sampled GPU slice and availability state.
func (g *GPUCollector) Status() (bool, []GPUInfo, string) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	copied := make([]GPUInfo, len(g.gpus))
	copy(copied, g.gpus)
	return g.available, copied, g.lastErr
}

// ParseNvidiaSMICSV parses the CSV output from nvidia-smi --query-gpu=... --format=csv,noheader,nounits.
func ParseNvidiaSMICSV(raw string) ([]GPUInfo, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	reader := csv.NewReader(strings.NewReader(trimmed))
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("parse nvidia-smi csv: %w", err)
	}
	gpus := make([]GPUInfo, 0, len(rows))
	for _, row := range rows {
		if len(row) < 11 {
			continue
		}
		memUsed := parseSMIFloat(row[5], 0)
		memTotal := parseSMIFloat(row[6], 0)
		ratio := 0.0
		if memTotal > 0 {
			ratio = memUsed / memTotal
		}
		gpus = append(gpus, GPUInfo{
			Index:        strings.TrimSpace(row[0]),
			Vendor:       "nvidia",
			Name:         strings.TrimSpace(row[1]),
			UUID:         strings.TrimSpace(row[2]),
			UtilGPU:      parseSMIFloat(row[3], 0),
			UtilMem:      parseSMIFloat(row[4], 0),
			MemUsedMiB:   memUsed,
			MemTotalMiB:  memTotal,
			MemUsedRatio: ratio,
			TemperatureC: parseSMIFloat(row[7], 0),
			PowerDrawW:   parseSMIFloat(row[8], 0),
			PowerLimitW:  parseSMIFloat(row[9], 0),
			FanSpeedPct:  parseSMIFloat(row[10], -1),
		})
	}
	return gpus, nil
}

// ParseRocmSMIJSON parses JSON output from rocm-smi into unified GPUInfo structs.
func ParseRocmSMIJSON(raw []byte) ([]GPUInfo, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	// Strip any non-JSON warning banner lines before the opening '{'
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}

	var doc map[string]map[string]any
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("parse rocm-smi json: %w", err)
	}

	// Count active GPU compute processes from the "system" section (PID keys with non-zero VRAM or known process name)
	activeProcs := 0
	if sysSec, ok := doc["system"]; ok {
		for k, v := range sysSec {
			if !strings.HasPrefix(k, "PID") {
				continue
			}
			line := fmt.Sprintf("%v", v)
			// Format: "<process_name>, <num_gpus>, <vram_bytes>, <sdma_us>, <cu_occupancy>"
			parts := strings.Split(line, ",")
			if len(parts) >= 3 {
				procName := strings.TrimSpace(parts[0])
				vramBytes := parseSMIFloat(parts[2], 0)
				if vramBytes > 0 || (procName != "" && !strings.EqualFold(procName, "unknown")) {
					activeProcs++
				}
			}
		}
	}

	type cardEntry struct {
		idxNum int
		idxStr string
		fields map[string]any
	}
	var cards []cardEntry
	for k, fields := range doc {
		if !strings.HasPrefix(k, "card") {
			continue
		}
		idxStr := strings.TrimPrefix(k, "card")
		idxNum, err := strconv.Atoi(idxStr)
		if err != nil {
			continue
		}
		cards = append(cards, cardEntry{idxNum: idxNum, idxStr: idxStr, fields: fields})
	}
	sort.Slice(cards, func(i, j int) bool {
		return cards[i].idxNum < cards[j].idxNum
	})

	gpus := make([]GPUInfo, 0, len(cards))
	for _, c := range cards {
		f := c.fields
		name := firstROCmString(f, "Card Series", "Card Model", "GFX Version")
		if name == "" {
			name = "AMD ROCm GPU"
		}
		if gfx := firstROCmString(f, "GFX Version"); gfx != "" && !strings.Contains(name, gfx) {
			name = fmt.Sprintf("%s (%s)", name, gfx)
		}
		uuid := firstROCmString(f, "Unique ID", "GUID")
		if uuid == "" {
			uuid = "rocm-card-" + c.idxStr
		}

		vramUsedB := firstROCmFloat(f, 0, "VRAM Total Used Memory (B)")
		vramTotalB := firstROCmFloat(f, 0, "VRAM Total Memory (B)")
		memUsedMiB := vramUsedB / (1024.0 * 1024.0)
		memTotalMiB := vramTotalB / (1024.0 * 1024.0)
		ratio := 0.0
		if memTotalMiB > 0 {
			ratio = memUsedMiB / memTotalMiB
		} else {
			pct := firstROCmFloat(f, 0, "GPU Memory Allocated (VRAM%)")
			if pct > 0 {
				ratio = pct / 100.0
			}
		}

		utilGPU := firstROCmFloat(f, 0, "GPU use (%)")
		utilMem := firstROCmFloat(f, 0, "GPU Memory Read/Write Activity (%)", "GPU Memory Allocated (VRAM%)")
		tempC := firstROCmFloat(f, 0, "Temperature (Sensor edge) (C)", "Temperature (Sensor junction) (C)", "Temperature (Sensor memory) (C)")
		powerW := firstROCmFloat(f, 0, "Average Graphics Package Power (W)", "Current Socket Graphics Package Power (W)")
		powerLimW := firstROCmFloat(f, 0, "Max Graphics Package Power (W)")
		fanPct := firstROCmFloat(f, -1, "Fan speed (%)")

		procCnt := 0
		if len(cards) == 1 {
			procCnt = activeProcs
		} else if activeProcs > 0 && ratio > 0.01 {
			procCnt = activeProcs
		}

		gpus = append(gpus, GPUInfo{
			Index:          c.idxStr,
			Vendor:         "amd",
			Name:           name,
			UUID:           uuid,
			UtilGPU:        utilGPU,
			UtilMem:        utilMem,
			MemUsedMiB:     memUsedMiB,
			MemTotalMiB:    memTotalMiB,
			MemUsedRatio:   ratio,
			TemperatureC:   tempC,
			PowerDrawW:     powerW,
			PowerLimitW:    powerLimW,
			FanSpeedPct:    fanPct,
			ComputeProcCnt: procCnt,
		})
	}
	return gpus, nil
}

func firstROCmString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprintf("%v", v))
			if s != "" && !strings.EqualFold(s, "N/A") {
				return s
			}
		}
	}
	return ""
}

func firstROCmFloat(m map[string]any, fallback float64, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprintf("%v", v))
			if s == "" || strings.EqualFold(s, "N/A") || strings.Contains(strings.ToLower(s), "not supported") {
				continue
			}
			if parsed, err := strconv.ParseFloat(s, 64); err == nil {
				return parsed
			}
		}
	}
	return fallback
}

func parseSMIFloat(s string, fallback float64) float64 {
	clean := strings.TrimSpace(s)
	if clean == "" || strings.EqualFold(clean, "N/A") || strings.Contains(strings.ToLower(clean), "not supported") {
		return fallback
	}
	v, err := strconv.ParseFloat(clean, 64)
	if err != nil {
		return fallback
	}
	return v
}
