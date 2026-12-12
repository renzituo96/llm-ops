package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"llm-ops/internal/config"
	"llm-ops/internal/discovery"
	"llm-ops/internal/server"
)

var version = "0.1.0"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve":
			runServe(os.Args[2:])
			return
		case "discover":
			runDiscover(os.Args[2:])
			return
		case "check":
			runCheck(os.Args[2:])
			return
		case "version", "--version", "-v":
			fmt.Printf("llm-guard %s\n", version)
			return
		case "help", "--help", "-h":
			printUsage()
			return
		}
	}
	// Default command is serve (supports `llm-guard -config ...` directly)
	runServe(os.Args[1:])
}

func printUsage() {
	fmt.Println("llm-guard - Lightweight LLM Stability Guard, Prober & Auto-Healer")
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  llm-guard serve    [-config config.yaml]            Run monitoring & auto-healing daemon")
	fmt.Println("  llm-guard discover [-format table|yaml|json]        Auto-discover LLM services on any custom port")
	fmt.Println("                     [-ports 18000,21434] [-endpoints http://...] [-scan-common]")
	fmt.Println("  llm-guard check    [-config config.yaml]            Validate configuration file")
	fmt.Println("  llm-guard version                                   Show version")
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	configPath := fs.String("config", envOrDefault("LLM_GUARD_CONFIG", "config.yaml"), "Path to config.yaml")
	_ = fs.Parse(args)

	cfgPreview, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR: failed to load config %q: %v\n", *configPath, err)
		os.Exit(1)
	}

	logger := newLogger(cfgPreview.Server.LogLevel)
	srv, err := server.New(*configPath, version, logger)
	if err != nil {
		logger.Error("failed to initialize server", "err", err)
		os.Exit(1)
	}

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	srv.StartBackgroundWorkers(rootCtx)

	httpServer := &http.Server{
		Addr:              srv.ListenAddress(),
		Handler:           srv.Handler(rootCtx),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Listen for SIGINT/SIGTERM (graceful shutdown) and SIGHUP (hot reload)
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	go func() {
		for sig := range sigCh {
			if sig == syscall.SIGHUP {
				logger.Info("received SIGHUP, reloading configuration")
				if err := srv.Reload(rootCtx); err != nil {
					logger.Error("config reload failed", "err", err)
				}
				continue
			}
			logger.Info("shutting down llm-guard", "signal", sig.String())
			rootCancel()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = httpServer.Shutdown(shutdownCtx)
			cancel()
			return
		}
	}()

	logger.Info("llm-guard started",
		"version", version,
		"listen", srv.ListenAddress(),
		"config", *configPath,
		"targets", len(cfgPreview.Targets),
	)

	if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		logger.Error("HTTP server error", "err", err)
		os.Exit(1)
	}
	srv.StopBackgroundWorkers()
}

func runDiscover(args []string) {
	fs := flag.NewFlagSet("discover", flag.ExitOnError)
	format := fs.String("format", "table", "Output format: table | yaml | json")
	dockerSocket := fs.String("docker-socket", "/var/run/docker.sock", "Docker Unix socket path")
	portsRaw := fs.String("ports", "", "Comma-separated custom ports to scan (e.g. 18000,21434,31000)")
	endpointsRaw := fs.String("endpoints", "", "Comma-separated custom endpoints (e.g. http://127.0.0.1:18000)")
	scanCommon := fs.Bool("scan-common", true, "Also probe common default LLM ports on localhost")
	timeoutStr := fs.String("timeout", "3s", "Per-endpoint HTTP probe timeout")
	_ = fs.Parse(args)

	opts := discovery.Options{
		DockerSocket:    *dockerSocket,
		ExtraPorts:      parseCSVInts(*portsRaw),
		ExtraEndpoints:  parseCSVStrings(*endpointsRaw),
		ScanCommonPorts: *scanCommon,
		Timeout:         config.ParseDurationOr(*timeoutStr, 3*time.Second),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	services := discovery.Discover(ctx, opts)
	switch strings.ToLower(*format) {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(services)
	case "yaml":
		fmt.Print(discovery.FormatYAML(services))
	default:
		if len(services) == 0 {
			fmt.Println("No running LLM services discovered automatically.")
			fmt.Println("Tip: specify custom ports with `llm-guard discover -ports 18000,21434` or `-endpoints http://127.0.0.1:9999`.")
			return
		}
		fmt.Printf("%-20s %-10s %-28s %-12s %-18s %s\n", "NAME", "ENGINE", "BASE_URL", "HEAL", "TARGET_REF", "MODEL")
		fmt.Println(strings.Repeat("-", 105))
		for _, s := range services {
			ref := s.DockerContainer
			if ref == "" {
				ref = s.SystemdService
			}
			if ref == "" {
				ref = "-"
			}
			model := s.Model
			if model == "" {
				model = "(auto)"
			}
			fmt.Printf("%-20s %-10s %-28s %-12s %-18s %s\n", s.Name, s.Engine, s.BaseURL, s.HealType, ref, model)
		}
	}
}

func runCheck(args []string) {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	configPath := fs.String("config", envOrDefault("LLM_GUARD_CONFIG", "config.yaml"), "Path to config.yaml")
	_ = fs.Parse(args)

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "INVALID config %q: %v\n", *configPath, err)
		os.Exit(1)
	}
	fmt.Printf("OK: %s is valid (%d targets configured, listen=%s)\n", *configPath, len(cfg.Targets), cfg.Server.Listen)
}

func newLogger(levelStr string) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseCSVStrings(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseCSVInts(raw string) []int {
	var out []int
	for _, s := range parseCSVStrings(raw) {
		if n, err := strconv.Atoi(s); err == nil && n > 0 && n <= 65535 {
			out = append(out, n)
		}
	}
	return out
}
