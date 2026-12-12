package discovery

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExtractPortsFromCommand(t *testing.T) {
	cmd := `python3 -m vllm.entrypoints.openai.api_server --host 0.0.0.0 --port 18000 OLLAMA_HOST=0.0.0.0:21434 PORT=31000`
	ports := extractPortsFromCommand(cmd)
	want := map[int]bool{18000: false, 21434: false, 31000: false}
	for _, p := range ports {
		if _, ok := want[p]; ok {
			want[p] = true
		}
	}
	for p, found := range want {
		if !found {
			t.Errorf("expected custom port %d to be extracted from command, got %v", p, ports)
		}
	}
}

func TestDiscoverCustomPortEndpoints(t *testing.T) {
	// Mock vLLM on arbitrary custom port
	vllmMux := http.NewServeMux()
	vllmMux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"object":"list","data":[{"id":"deepseek-r1-32b","owned_by":"vllm"}]}`)
	})
	vllmMux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "# TYPE vllm:gpu_cache_usage_perc gauge\nvllm:gpu_cache_usage_perc 0.4\n")
	})
	vllmSrv := httptest.NewServer(vllmMux)
	defer vllmSrv.Close()

	// Mock Ollama on another arbitrary custom port
	ollamaMux := http.NewServeMux()
	ollamaMux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"models":[{"name":"qwen2.5:14b"}]}`)
	})
	ollamaSrv := httptest.NewServer(ollamaMux)
	defer ollamaSrv.Close()

	services := Discover(context.Background(), Options{
		DockerSocket:    "/nonexistent-docker.sock",
		ExtraEndpoints:  []string{vllmSrv.URL, ollamaSrv.URL},
		ScanCommonPorts: false,
		Timeout:         2 * time.Second,
	})

	if len(services) != 2 {
		t.Fatalf("expected 2 discovered custom-port services, got %d: %+v", len(services), services)
	}

	yamlOut := FormatYAML(services)
	if !strings.Contains(yamlOut, "deepseek-r1-32b") || !strings.Contains(yamlOut, "qwen2.5:14b") {
		t.Fatalf("expected discovered model names in YAML output:\n%s", yamlOut)
	}
}

func TestParseProcNetTCPListeners(t *testing.T) {
	// 0x46A1 == 18081, 0x2CAA == 11434, state 0A = LISTEN, state 01 = ESTABLISHED
	sample := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:46A1 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 123456 1 0000000000000000 100 0 0 10 0
   1: 0100007F:2CAA 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 234567 1 0000000000000000 100 0 0 10 0
   2: 0100007F:1F40 0100007F:9999 01 00000000:00000000 00:00000000 00000000     0        0 345678 1 0000000000000000 100 0 0 10 0
`
	got := parseProcNetTCPListeners(sample)
	if len(got) != 2 {
		t.Fatalf("expected 2 listening sockets, got %d: %v", len(got), got)
	}
	if got["123456"] != 18081 || got["234567"] != 11434 {
		t.Fatalf("unexpected parsed /proc/net/tcp ports: %v", got)
	}
}
