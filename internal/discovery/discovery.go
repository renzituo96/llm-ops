package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"llm-ops/internal/dockerapi"
	"llm-ops/internal/probe"
)

// Options controls multi-signal LLM service discovery (including arbitrary custom ports).
type Options struct {
	DockerSocket    string
	ExtraPorts      []int
	ExtraEndpoints  []string
	ScanCommonPorts bool
	Timeout         time.Duration
}

// DiscoveredService represents a live LLM inference service found on any port (default or custom).
type DiscoveredService struct {
	Name            string `json:"name"`
	Engine          string `json:"engine"`
	BaseURL         string `json:"base_url"`
	Port            int    `json:"port"`
	Model           string `json:"model,omitempty"`
	MetricsURL      string `json:"metrics_url,omitempty"`
	Source          string `json:"source"` // docker | host-process | port-scan | explicit
	HealType        string `json:"heal_type"`
	DockerContainer string `json:"docker_container,omitempty"`
	SystemdService  string `json:"systemd_service,omitempty"`
	PID             int    `json:"pid,omitempty"`
	Verified        bool   `json:"verified"`
}

type candidate struct {
	baseURL         string
	port            int
	engineHint      string
	nameHint        string
	source          string
	healType        string
	dockerContainer string
	systemdService  string
	pid             int
}

var (
	commonDefaultPorts = []int{8000, 11434, 30000, 8080, 9997, 23333, 8001, 8081, 3000, 5000, 7860}
	portFlagRegex      = regexp.MustCompile(`(?:--port|--server-port|-p)\s*[=\s]\s*(\d{2,5})`)
	envPortRegex       = regexp.MustCompile(`(?:^|\s)(?:PORT|VLLM_PORT|SGLANG_PORT|LLAMA_ARG_PORT)=(\d{2,5})`)
	ollamaHostRegex    = regexp.MustCompile(`OLLAMA_HOST=[^:\s]*:(\d{2,5})`)
	ssPIDRegex         = regexp.MustCompile(`pid=(\d+)`)
	systemdUnitRegex   = regexp.MustCompile(`/([A-Za-z0-9@._-]+\.service)\b`)
)

// Discover scans Docker containers (all ports), host listening processes (all custom ports),
// and optional explicit/common ports, then verifies each candidate via HTTP fingerprinting.
func Discover(ctx context.Context, opts Options) []DiscoveredService {
	if opts.Timeout <= 0 {
		opts.Timeout = 3 * time.Second
	}
	if opts.DockerSocket == "" {
		opts.DockerSocket = "/var/run/docker.sock"
	}

	// Deduplicate candidates keyed by normalized baseURL
	candMap := make(map[string]candidate)
	addCandidate := func(c candidate) {
		key := strings.TrimRight(c.baseURL, "/")
		if key == "" {
			return
		}
		if existing, ok := candMap[key]; ok {
			// Merge richer metadata (docker/systemd info wins over generic port scan)
			if existing.dockerContainer == "" && c.dockerContainer != "" {
				existing.dockerContainer = c.dockerContainer
				existing.healType = "docker"
				existing.source = c.source
			}
			if existing.systemdService == "" && c.systemdService != "" {
				existing.systemdService = c.systemdService
				if existing.healType == "" || existing.healType == "none" {
					existing.healType = "systemd"
				}
			}
			if existing.engineHint == "" && c.engineHint != "" {
				existing.engineHint = c.engineHint
			}
			if existing.nameHint == "" && c.nameHint != "" {
				existing.nameHint = c.nameHint
			}
			candMap[key] = existing
			return
		}
		candMap[key] = c
	}

	// Signal 1: Docker containers (discovers ANY mapped or host-network custom port!)
	for _, c := range scanDockerContainers(ctx, opts.DockerSocket) {
		addCandidate(c)
	}

	// Signal 2: Host listening TCP sockets & process cmdline (discovers ANY custom port on host!)
	// Tries `ss` first, then falls back to pure-Go `/proc/net/tcp` + `/proc/<pid>` inspection
	// (works even inside minimal GPU containers with neither `docker` nor `ss` installed!).
	hostCands := scanHostListeningProcesses(ctx)
	if len(hostCands) == 0 {
		hostCands = scanProcListeningSockets()
	}
	for _, c := range hostCands {
		addCandidate(c)
	}

	// Signal 3: Explicit endpoints supplied by user
	for _, ep := range opts.ExtraEndpoints {
		ep = strings.TrimSpace(ep)
		if ep == "" {
			continue
		}
		if !strings.HasPrefix(ep, "http://") && !strings.HasPrefix(ep, "https://") {
			ep = "http://" + ep
		}
		port := extractURLPort(ep)
		addCandidate(candidate{
			baseURL:  strings.TrimRight(ep, "/"),
			port:     port,
			source:   "explicit",
			healType: "none",
		})
	}

	// Signal 4: Explicit custom ports supplied by user
	for _, port := range opts.ExtraPorts {
		if port <= 0 || port > 65535 {
			continue
		}
		addCandidate(candidate{
			baseURL:  fmt.Sprintf("http://127.0.0.1:%d", port),
			port:     port,
			source:   "port-scan",
			healType: "none",
		})
	}

	// Signal 5: Common default ports (fallback if container/ss inspection wasn't accessible)
	if opts.ScanCommonPorts {
		for _, port := range commonDefaultPorts {
			addCandidate(candidate{
				baseURL:  fmt.Sprintf("http://127.0.0.1:%d", port),
				port:     port,
				source:   "port-scan",
				healType: "none",
			})
		}
	}

	// Concurrently fingerprint all candidates via lightweight HTTP requests
	client := &http.Client{
		Timeout: opts.Timeout,
		Transport: &http.Transport{
			DialContext: (&net.Dialer{Timeout: opts.Timeout}).DialContext,
		},
	}

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		results []DiscoveredService
	)

	sem := make(chan struct{}, 12)
	for _, c := range candMap {
		cand := c
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			svc, ok := fingerprintCandidate(ctx, client, cand)
			if !ok {
				return
			}
			mu.Lock()
			results = append(results, svc)
			mu.Unlock()
		}()
	}
	wg.Wait()

	// Sort deterministically by port, then name
	sort.Slice(results, func(i, j int) bool {
		if results[i].Port != results[j].Port {
			return results[i].Port < results[j].Port
		}
		return results[i].Name < results[j].Name
	})

	// Ensure unique service names
	usedNames := make(map[string]int, len(results))
	for i := range results {
		base := results[i].Name
		if usedNames[base] > 0 {
			results[i].Name = fmt.Sprintf("%s-%d", base, results[i].Port)
		}
		usedNames[base]++
	}
	return results
}

func scanDockerContainers(ctx context.Context, socketPath string) []candidate {
	dc := dockerapi.NewClient(socketPath)
	if !dc.Available() {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	containers, err := dc.ListContainers(qCtx)
	if err != nil {
		return nil
	}

	var out []candidate
	for _, ct := range containers {
		if ct.State != "running" {
			continue
		}
		name := ""
		if len(ct.Names) > 0 {
			name = strings.TrimPrefix(ct.Names[0], "/")
		}
		// Skip our own monitoring stack containers
		if isMonitoringContainer(name, ct.Image) {
			continue
		}

		engineHint := detectEngineFromText(ct.Image + " " + ct.Command + " " + name)

		// Collect all published host ports regardless of whether they are default or custom
		ports := make(map[int]struct{})
		for _, pb := range ct.Ports {
			if pb.Type == "tcp" && pb.PublicPort > 0 {
				ports[pb.PublicPort] = struct{}{}
			}
		}

		// For host-network containers (no PublicPort mappings), inspect Env & Cmd for custom ports
		if len(ports) == 0 && (ct.HostCfg.NetworkMode == "host" || engineHint != "") {
			inspectCtx, iCancel := context.WithTimeout(ctx, 3*time.Second)
			info, iErr := dc.InspectContainer(inspectCtx, ct.ID)
			iCancel()
			if iErr == nil && info != nil {
				cmdJoined := strings.Join(info.Config.Cmd, " ") + " " + strings.Join(info.Config.Env, " ")
				if engineHint == "" {
					engineHint = detectEngineFromText(info.Config.Image + " " + cmdJoined)
				}
				for _, p := range extractPortsFromCommand(cmdJoined) {
					ports[p] = struct{}{}
				}
				// If still no explicit port flag, try engine's conventional port
				if len(ports) == 0 && engineHint != "" {
					if dp := defaultPortForEngine(engineHint); dp > 0 {
						ports[dp] = struct{}{}
					}
				}
			}
		}

		// Only probe containers that look like LLM services OR expose HTTP-like ports
		if engineHint == "" && len(ports) == 0 {
			continue
		}
		for port := range ports {
			// Avoid probing non-HTTP infrastructure ports unless explicitly recognized as LLM
			if engineHint == "" && isIgnoredInfraPort(port) {
				continue
			}
			out = append(out, candidate{
				baseURL:         fmt.Sprintf("http://127.0.0.1:%d", port),
				port:            port,
				engineHint:      engineHint,
				nameHint:        sanitizeTargetName(name),
				source:          "docker",
				healType:        "docker",
				dockerContainer: name,
			})
		}
	}
	return out
}

func scanHostListeningProcesses(ctx context.Context) []candidate {
	ssBin, err := exec.LookPath("ss")
	if err != nil {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	raw, err := exec.CommandContext(qCtx, ssBin, "-tlnpH").Output()
	if err != nil {
		return nil
	}

	var out []candidate
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		localAddr := fields[3]
		port := extractPortFromSocketAddr(localAddr)
		if port <= 0 || isIgnoredInfraPort(port) {
			continue
		}

		pid := 0
		if m := ssPIDRegex.FindStringSubmatch(line); len(m) == 2 {
			pid, _ = strconv.Atoi(m[1])
		}

		cmdline := line
		systemdSvc := ""
		if pid > 0 {
			if rawCmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && len(rawCmd) > 0 {
				cmdline = strings.ReplaceAll(string(rawCmd), "\x00", " ")
			}
			systemdSvc = detectSystemdUnitForPID(pid)
		}

		engineHint := detectEngineFromText(cmdline)

		healType := "none"
		if systemdSvc != "" {
			healType = "systemd"
		}
		nameHint := engineHint
		if systemdSvc != "" {
			nameHint = sanitizeTargetName(strings.TrimSuffix(systemdSvc, ".service"))
		}

		out = append(out, candidate{
			baseURL:        fmt.Sprintf("http://127.0.0.1:%d", port),
			port:           port,
			engineHint:     engineHint,
			nameHint:       nameHint,
			source:         "host-process",
			healType:       healType,
			systemdService: systemdSvc,
			pid:            pid,
		})
	}
	return out
}

// scanProcListeningSockets discovers ALL local TCP listening ports directly from Linux /proc
// without requiring `ss`, `netstat`, `lsof`, or `docker`.
func scanProcListeningSockets() []candidate {
	inodePorts := make(map[string]int)
	for _, procFile := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(procFile)
		if err != nil {
			continue
		}
		for inode, port := range parseProcNetTCPListeners(string(data)) {
			if !isIgnoredInfraPort(port) {
				inodePorts[inode] = port
			}
		}
	}
	if len(inodePorts) == 0 {
		return nil
	}

	// Best-effort map socket inodes -> owning PID & cmdline
	portPID := make(map[int]int)
	portCmd := make(map[int]string)
	entries, err := os.ReadDir("/proc")
	if err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(ent.Name())
			if err != nil || pid <= 0 {
				continue
			}
			fdDir := fmt.Sprintf("/proc/%d/fd", pid)
			fds, err := os.ReadDir(fdDir)
			if err != nil {
				continue
			}
			for _, fd := range fds {
				link, err := os.Readlink(fdDir + "/" + fd.Name())
				if err != nil || !strings.HasPrefix(link, "socket:[") || !strings.HasSuffix(link, "]") {
					continue
				}
				inode := link[len("socket:[") : len(link)-1]
				if port, ok := inodePorts[inode]; ok {
					portPID[port] = pid
					if rawCmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && len(rawCmd) > 0 {
						portCmd[port] = strings.ReplaceAll(string(rawCmd), "\x00", " ")
					}
				}
			}
		}
	}

	seenPort := make(map[int]struct{})
	var out []candidate
	for _, port := range inodePorts {
		if _, dup := seenPort[port]; dup {
			continue
		}
		seenPort[port] = struct{}{}

		pid := portPID[port]
		cmdline := portCmd[port]
		systemdSvc := ""
		if pid > 0 {
			systemdSvc = detectSystemdUnitForPID(pid)
		}
		engineHint := detectEngineFromText(cmdline)
		healType := "none"
		if systemdSvc != "" {
			healType = "systemd"
		}
		nameHint := engineHint
		if systemdSvc != "" {
			nameHint = sanitizeTargetName(strings.TrimSuffix(systemdSvc, ".service"))
		}

		out = append(out, candidate{
			baseURL:        fmt.Sprintf("http://127.0.0.1:%d", port),
			port:           port,
			engineHint:     engineHint,
			nameHint:       nameHint,
			source:         "host-proc",
			healType:       healType,
			systemdService: systemdSvc,
			pid:            pid,
		})
	}
	return out
}

// parseProcNetTCPListeners parses Linux /proc/net/tcp or /proc/net/tcp6 content
// and returns a map of socket inode -> listening TCP port (state == 0A).
func parseProcNetTCPListeners(content string) map[string]int {
	res := make(map[string]int)
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		if i == 0 {
			continue // header
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		// State 0A == TCP_LISTEN
		if !strings.EqualFold(fields[3], "0A") {
			continue
		}
		localAddr := fields[1]
		colon := strings.LastIndexByte(localAddr, ':')
		if colon < 0 || colon+1 >= len(localAddr) {
			continue
		}
		port64, err := strconv.ParseInt(localAddr[colon+1:], 16, 32)
		if err != nil || port64 <= 0 || port64 > 65535 {
			continue
		}
		inode := fields[9]
		if inode != "" && inode != "0" {
			res[inode] = int(port64)
		}
	}
	return res
}

func fingerprintCandidate(ctx context.Context, client *http.Client, cand candidate) (DiscoveredService, bool) {
	base := strings.TrimRight(cand.baseURL, "/")
	svc := DiscoveredService{
		Engine:          cand.engineHint,
		BaseURL:         base,
		Port:            cand.port,
		Source:          cand.source,
		HealType:        cand.healType,
		DockerContainer: cand.dockerContainer,
		SystemdService:  cand.systemdService,
		PID:             cand.pid,
	}

	// 1. Check Ollama /api/tags
	if code, body, err := quickGET(ctx, client, base+"/api/tags"); err == nil && code == http.StatusOK {
		var tags struct {
			Models []struct {
				Name string `json:"name"`
			} `json:"models"`
		}
		if json.Unmarshal(body, &tags) == nil && strings.Contains(string(body), `"models"`) {
			svc.Engine = "ollama"
			svc.Verified = true
			if len(tags.Models) > 0 {
				svc.Model = tags.Models[0].Name
			}
		}
	}

	// 2. Check OpenAI-compatible /v1/models (vLLM, SGLang, llama.cpp, TGI, Xinference, LMDeploy, LocalAI, etc.)
	if !svc.Verified {
		if code, body, err := quickGET(ctx, client, base+"/v1/models"); err == nil && code == http.StatusOK {
			var resp struct {
				Object string `json:"object"`
				Data   []struct {
					ID      string `json:"id"`
					OwnedBy string `json:"owned_by"`
				} `json:"data"`
			}
			if json.Unmarshal(body, &resp) == nil && (resp.Object == "list" || len(resp.Data) > 0) {
				svc.Verified = true
				if len(resp.Data) > 0 {
					svc.Model = resp.Data[0].ID
					owner := strings.ToLower(resp.Data[0].OwnedBy)
					if det := detectEngineFromText(owner); det != "" {
						svc.Engine = det
					}
				}
				if svc.Engine == "" {
					svc.Engine = "openai"
				}
			}
		}
	}

	// 3. Check TGI /info endpoint
	if !svc.Verified {
		if code, body, err := quickGET(ctx, client, base+"/info"); err == nil && code == http.StatusOK {
			var info struct {
				ModelID string `json:"model_id"`
			}
			if json.Unmarshal(body, &info) == nil && info.ModelID != "" {
				svc.Engine = "tgi"
				svc.Model = info.ModelID
				svc.Verified = true
			}
		}
	}

	// 4. Probe native /metrics to confirm Prometheus support & refine engine detection
	if code, body, err := quickGET(ctx, client, base+"/metrics"); err == nil && code == http.StatusOK {
		text := string(body)
		if strings.Contains(text, "# HELP") || strings.Contains(text, "# TYPE") {
			parsed := probe.ParseEnginePrometheusMetrics(text)
			if parsed.DetectedEngine != "" {
				svc.Engine = parsed.DetectedEngine
				svc.MetricsURL = base + "/metrics"
				svc.Verified = true
			} else if svc.Verified {
				svc.MetricsURL = base + "/metrics"
			}
		}
	}

	// 5. If it came from a strong Docker/process LLM hint and responds 200 on /health (e.g., auth-protected /v1/models), still include it!
	if !svc.Verified && cand.engineHint != "" {
		if code, _, err := quickGET(ctx, client, base+"/health"); err == nil && code >= 200 && code < 500 {
			svc.Engine = cand.engineHint
			svc.Verified = true
		}
	}

	if !svc.Verified {
		return DiscoveredService{}, false
	}
	if svc.Engine == "" {
		svc.Engine = "auto"
	}
	if cand.nameHint != "" {
		svc.Name = cand.nameHint
	} else {
		svc.Name = fmt.Sprintf("%s-%d", svc.Engine, svc.Port)
	}
	if svc.HealType == "" {
		svc.HealType = "none"
	}
	return svc, true
}

func quickGET(ctx context.Context, client *http.Client, endpoint string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	return resp.StatusCode, body, err
}

// DetectEngineFromText identifies mainstream open-source LLM frameworks from image/cmdline/owner text.
func detectEngineFromText(text string) string {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "vllm"):
		return "vllm"
	case strings.Contains(lower, "sglang"):
		return "sglang"
	case strings.Contains(lower, "ollama"):
		return "ollama"
	case strings.Contains(lower, "llama-server") || strings.Contains(lower, "llama.cpp") || strings.Contains(lower, "llamacpp") || strings.Contains(lower, "llama_cpp"):
		return "llamacpp"
	case strings.Contains(lower, "text-generation-inference") || strings.Contains(lower, "text-generation-launcher") || strings.Contains(lower, "ghcr.io/huggingface/text-generation"):
		return "tgi"
	case strings.Contains(lower, "xinference"):
		return "xinference"
	case strings.Contains(lower, "lmdeploy"):
		return "lmdeploy"
	case strings.Contains(lower, "local-ai") || strings.Contains(lower, "localai"):
		return "localai"
	case strings.Contains(lower, "tabbyapi") || strings.Contains(lower, "litellm") || strings.Contains(lower, "fastchat") || strings.Contains(lower, "koboldcpp"):
		return "openai"
	default:
		return ""
	}
}

func extractPortsFromCommand(text string) []int {
	seen := make(map[int]struct{})
	var out []int
	add := func(s string) {
		p, err := strconv.Atoi(s)
		if err == nil && p > 0 && p <= 65535 {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
	}
	for _, m := range portFlagRegex.FindAllStringSubmatch(text, -1) {
		if len(m) == 2 {
			add(m[1])
		}
	}
	for _, m := range envPortRegex.FindAllStringSubmatch(text, -1) {
		if len(m) == 2 {
			add(m[1])
		}
	}
	for _, m := range ollamaHostRegex.FindAllStringSubmatch(text, -1) {
		if len(m) == 2 {
			add(m[1])
		}
	}
	return out
}

func defaultPortForEngine(engine string) int {
	switch engine {
	case "vllm":
		return 8000
	case "ollama":
		return 11434
	case "sglang":
		return 30000
	case "llamacpp", "tgi", "localai":
		return 8080
	case "xinference":
		return 9997
	case "lmdeploy":
		return 23333
	default:
		return 0
	}
}

func detectSystemdUnitForPID(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	m := systemdUnitRegex.FindStringSubmatch(string(data))
	if len(m) == 2 {
		unit := m[1]
		if !strings.HasPrefix(unit, "docker") && !strings.HasPrefix(unit, "containerd") && !strings.HasPrefix(unit, "user@") {
			return unit
		}
	}
	return ""
}

func extractPortFromSocketAddr(addr string) int {
	// Handles 0.0.0.0:18000, *:11434, [::]:8000, [::1]:8080, 127.0.0.1:23333
	idx := strings.LastIndexByte(addr, ':')
	if idx < 0 || idx+1 >= len(addr) {
		return 0
	}
	p, err := strconv.Atoi(addr[idx+1:])
	if err != nil {
		return 0
	}
	return p
}

func extractURLPort(rawURL string) int {
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0
	}
	if ps := u.Port(); ps != "" {
		p, _ := strconv.Atoi(ps)
		return p
	}
	if u.Scheme == "https" {
		return 443
	}
	return 80
}

func isMonitoringContainer(name, image string) bool {
	s := strings.ToLower(name + " " + image)
	for _, kw := range []string{"llm-guard", "prometheus", "grafana", "alertmanager", "node-exporter", "dcgm-exporter"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func isIgnoredInfraPort(port int) bool {
	switch port {
	case 22, 53, 3001, 3306, 5432, 6379, 8888, 9090, 9093, 9100, 9108, 9400, 27017:
		return true
	default:
		return false
	}
}

func sanitizeTargetName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else if r == '.' || r == '/' || r == ' ' {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "llm-target"
	}
	return res
}

// FormatYAML renders discovered services as a ready-to-use targets: YAML block for config.yaml.
func FormatYAML(services []DiscoveredService) string {
	if len(services) == 0 {
		return "targets: []\n"
	}
	var sb strings.Builder
	sb.WriteString("targets:\n")
	for _, s := range services {
		healEnabled := s.HealType == "docker" || s.HealType == "systemd"
		sb.WriteString(fmt.Sprintf("  - name: %q\n", s.Name))
		sb.WriteString(fmt.Sprintf("    engine: %q\n", s.Engine))
		sb.WriteString(fmt.Sprintf("    base_url: %q\n", s.BaseURL))
		sb.WriteString("    api_key: \"\"\n")
		sb.WriteString(fmt.Sprintf("    model: %q\n", s.Model))
		sb.WriteString("    health_path: \"\"\n")
		sb.WriteString(fmt.Sprintf("    metrics_url: %q\n", s.MetricsURL))
		sb.WriteString("    probe:\n")
		sb.WriteString("      l1_interval: \"15s\"\n")
		sb.WriteString("      l1_timeout: \"5s\"\n")
		sb.WriteString("      l2_enabled: true\n")
		sb.WriteString("      l2_interval: \"60s\"\n")
		sb.WriteString("      l2_timeout: \"25s\"\n")
		sb.WriteString("      l2_prompt: \"hi\"\n")
		sb.WriteString("      l2_max_tokens: 1\n")
		sb.WriteString("    heal:\n")
		sb.WriteString(fmt.Sprintf("      enabled: %t\n", healEnabled))
		sb.WriteString(fmt.Sprintf("      type: %q\n", s.HealType))
		sb.WriteString(fmt.Sprintf("      docker_container: %q\n", s.DockerContainer))
		sb.WriteString(fmt.Sprintf("      systemd_service: %q\n", s.SystemdService))
		sb.WriteString("      restart_command: \"\"\n")
		sb.WriteString("      failure_threshold: 3\n")
		sb.WriteString("      cooldown: \"2m\"\n")
		sb.WriteString("      max_restarts: 3\n")
		sb.WriteString("      restart_window: \"15m\"\n")
		sb.WriteString("      snapshot_lines: 200\n")
	}
	return sb.String()
}
