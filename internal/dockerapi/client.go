package dockerapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Client is a minimal, zero-dependency HTTP client communicating over the Docker Unix socket.
type Client struct {
	socketPath string
	httpClient *http.Client
}

// ContainerSummary represents an item returned by GET /containers/json.
type ContainerSummary struct {
	ID      string            `json:"Id"`
	Names   []string          `json:"Names"`
	Image   string            `json:"Image"`
	Command string            `json:"Command"`
	State   string            `json:"State"`
	Status  string            `json:"Status"`
	Labels  map[string]string `json:"Labels"`
	Ports   []PortBinding     `json:"Ports"`
	HostCfg struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
}

type PortBinding struct {
	IP          string `json:"IP"`
	PrivatePort int    `json:"PrivatePort"`
	PublicPort  int    `json:"PublicPort"`
	Type        string `json:"Type"`
}

// ContainerInspect represents key runtime health fields from GET /containers/{id}/json.
type ContainerInspect struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	RestartCount int    `json:"RestartCount"`
	State        struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		OOMKilled  bool   `json:"OOMKilled"`
		Restarting bool   `json:"Restarting"`
		Pid        int    `json:"Pid"`
		ExitCode   int    `json:"ExitCode"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
	Config struct {
		Image string   `json:"Image"`
		Cmd   []string `json:"Cmd"`
		Env   []string `json:"Env"`
	} `json:"Config"`
}

// ContainerStats captures lightweight memory usage from one-shot stats API.
type ContainerStats struct {
	MemoryStats struct {
		Usage uint64 `json:"usage"`
		Limit uint64 `json:"limit"`
		Stats struct {
			Cache             uint64 `json:"cache"`
			InactiveFile      uint64 `json:"inactive_file"`
			TotalInactiveFile uint64 `json:"total_inactive_file"`
		} `json:"stats"`
	} `json:"memory_stats"`
}

// WorkingSetMemory returns memory usage excluding reclaimable file cache (matching docker stats).
func (s *ContainerStats) WorkingSetMemory() uint64 {
	cache := s.MemoryStats.Stats.InactiveFile
	if cache == 0 {
		cache = s.MemoryStats.Stats.TotalInactiveFile
	}
	if cache == 0 {
		cache = s.MemoryStats.Stats.Cache
	}
	if s.MemoryStats.Usage > cache {
		return s.MemoryStats.Usage - cache
	}
	return s.MemoryStats.Usage
}

// NewClient initializes a Docker Engine Unix socket client.
func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = "/var/run/docker.sock"
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}
	return &Client{
		socketPath: socketPath,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   20 * time.Second,
		},
	}
}

// Available returns true if the Docker Unix socket exists on disk.
func (c *Client) Available() bool {
	if c == nil || c.socketPath == "" {
		return false
	}
	_, err := os.Stat(c.socketPath)
	return err == nil
}

// ListContainers returns currently running containers.
func (c *Client) ListContainers(ctx context.Context) ([]ContainerSummary, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("docker list containers HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out []ContainerSummary
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// InspectContainer retrieves detailed container state including OOMKilled and RestartCount.
func (c *Client) InspectContainer(ctx context.Context, nameOrID string) (*ContainerInspect, error) {
	endpoint := fmt.Sprintf("http://docker/containers/%s/json", url.PathEscape(nameOrID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("docker inspect %q HTTP %d: %s", nameOrID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out ContainerInspect
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ContainerMemoryStats queries a single one-shot stats snapshot (stream=false&one-shot=true).
func (c *Client) ContainerMemoryStats(ctx context.Context, nameOrID string) (*ContainerStats, error) {
	endpoint := fmt.Sprintf("http://docker/containers/%s/stats?stream=false&one-shot=true", url.PathEscape(nameOrID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("docker stats %q HTTP %d: %s", nameOrID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out ContainerStats
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ContainerLogs retrieves the last N lines of stdout/stderr from a container (handling Docker multiplexed frames).
func (c *Client) ContainerLogs(ctx context.Context, nameOrID string, tailLines int) (string, error) {
	if tailLines <= 0 {
		tailLines = 200
	}
	endpoint := fmt.Sprintf("http://docker/containers/%s/logs?stdout=1&stderr=1&timestamps=1&tail=%d", url.PathEscape(nameOrID), tailLines)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", fmt.Errorf("docker logs %q HTTP %d: %s", nameOrID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return "", err
	}
	return demuxDockerStream(raw), nil
}

// RestartContainer triggers a graceful Docker container restart with a stop timeout in seconds.
func (c *Client) RestartContainer(ctx context.Context, nameOrID string, timeoutSec int) error {
	if timeoutSec <= 0 {
		timeoutSec = 15
	}
	endpoint := fmt.Sprintf("http://docker/containers/%s/restart?t=%d", url.PathEscape(nameOrID), timeoutSec)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return err
	}
	// Give slightly more HTTP timeout than stop timeout so restart finishes cleanly.
	client := &http.Client{
		Transport: c.httpClient.Transport,
		Timeout:   time.Duration(timeoutSec+30) * time.Second,
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("docker restart %q HTTP %d: %s", nameOrID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// demuxDockerStream strips the 8-byte Docker multiplexed log headers when present (non-TTY containers).
func demuxDockerStream(raw []byte) string {
	if len(raw) < 8 {
		return string(raw)
	}
	// Check if first frame matches Docker stream header: stream type 1 (stdout) or 2 (stderr), bytes 1..3 zero.
	if (raw[0] != 1 && raw[0] != 2) || raw[1] != 0 || raw[2] != 0 || raw[3] != 0 {
		return string(raw)
	}
	var out bytes.Buffer
	offset := 0
	for offset+8 <= len(raw) {
		streamType := raw[offset]
		if (streamType != 1 && streamType != 2) || raw[offset+1] != 0 || raw[offset+2] != 0 || raw[offset+3] != 0 {
			// Fallback to remaining raw content if stream isn't strictly framed
			out.Write(raw[offset:])
			break
		}
		frameLen := int(binary.BigEndian.Uint32(raw[offset+4 : offset+8]))
		offset += 8
		if frameLen < 0 || offset+frameLen > len(raw) {
			out.Write(raw[offset:])
			break
		}
		out.Write(raw[offset : offset+frameLen])
		offset += frameLen
	}
	return out.String()
}
