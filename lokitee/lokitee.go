// Package lokitee intercepts os.Stdout, mirrors writes to the original stdout,
// and pushes each line to Grafana Loki via HTTP.
//
// Designed as a non-invasive supplement to existing zap-based loggers:
// after StdoutTee is called, any process that writes JSON log lines to stdout
// (e.g. zap, zerolog, log/slog) will automatically also be pushed to Loki.
// No modification to the underlying logger is required.
//
// Usage:
//
//	func main() {
//	    cleanup, err := lokitee.StdoutTee(lokitee.ConfigFromEnv())
//	    if err == nil {
//	        defer cleanup()
//	    }
//	    // ... initialize your existing logger AFTER StdoutTee ...
//	}
package lokitee

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// Config controls Loki tee behaviour.
type Config struct {
	// AppName is the value of the "service" Loki label. Required when LokiURL is set.
	AppName string
	// Environment is the value of the "environment" Loki label. Default: "dev".
	Environment string
	// LokiURL is the full Loki push endpoint, e.g. http://loki:3100/loki/api/v1/push.
	// Empty disables the tee (StdoutTee returns a noop cleanup).
	LokiURL string
	// BatchSize is the number of log entries per batch. Default: 100.
	BatchSize int
	// BatchWait is the maximum time to wait before flushing a partial batch. Default: 1s.
	BatchWait time.Duration
	// BufferSize is the capacity of the internal channel between the stdout reader
	// and the Loki sender. When full, additional log lines are dropped. Default: 8192.
	BufferSize int
	// MaxRetries is the maximum number of HTTP retry attempts on push failure. Default: 3.
	MaxRetries int
	// RetryBaseWait is the base wait for exponential backoff. Default: 500ms.
	RetryBaseWait time.Duration
	// HTTPTimeout is the per-request timeout for the Loki push. Default: 10s.
	HTTPTimeout time.Duration
}

// ConfigFromEnv builds a Config from environment variables.
//
// Recognized variables:
//
//	LOKI_URL          — Loki push endpoint (empty disables the tee)
//	LOKI_APP_NAME     — service label; falls back to SERVICE_NAME
//	LOKI_ENV          — environment label; falls back to APP_ENV; default "dev"
//	LOKI_BATCH_SIZE   — int, default 100
//	LOKI_BATCH_WAIT   — time.Duration, default 1s
//	LOKI_BUFFER_SIZE  — int, default 8192
func ConfigFromEnv() Config {
	cfg := Config{
		LokiURL:     os.Getenv("LOKI_URL"),
		AppName:     firstNonEmpty(os.Getenv("LOKI_APP_NAME"), os.Getenv("SERVICE_NAME")),
		Environment: firstNonEmpty(os.Getenv("LOKI_ENV"), os.Getenv("APP_ENV"), "dev"),
	}
	if v := os.Getenv("LOKI_BATCH_SIZE"); v != "" {
		if n, err := parseIntPositive(v); err == nil {
			cfg.BatchSize = n
		}
	}
	if v := os.Getenv("LOKI_BATCH_WAIT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.BatchWait = d
		}
	}
	if v := os.Getenv("LOKI_BUFFER_SIZE"); v != "" {
		if n, err := parseIntPositive(v); err == nil {
			cfg.BufferSize = n
		}
	}
	return cfg
}

// StdoutTee replaces os.Stdout with a pipe and starts background goroutines that:
//  1. mirror every line back to the original stdout (so Railway/container logs still work)
//  2. ship every line to Loki as a single log entry
//
// If cfg.LokiURL is empty, StdoutTee is a no-op and returns a noop cleanup.
//
// The returned cleanup function MUST be called (typically via defer) before
// process exit. It restores os.Stdout, drains the buffer, and flushes pending
// pushes to Loki.
//
// StdoutTee must be called BEFORE any logger that holds a reference to os.Stdout
// (e.g. before zap.New). Otherwise the logger captures the original *os.File and
// the tee will not see its writes.
func StdoutTee(cfg Config) (func(), error) {
	if cfg.LokiURL == "" {
		return func() {}, nil
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return func() {}, err
	}

	r, w, err := os.Pipe()
	if err != nil {
		return func() {}, fmt.Errorf("lokitee: pipe: %w", err)
	}

	originalStdout := os.Stdout
	os.Stdout = w

	client := newClient(cfg)
	client.start()

	var readerWG sync.WaitGroup
	readerWG.Add(1)
	go func() {
		defer readerWG.Done()
		scanner := bufio.NewScanner(r)
		// Allow log lines up to 1 MiB. zap default truncation is much smaller.
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			// 1. Mirror back to the real stdout so Railway/container log capture still works.
			fmt.Fprintln(originalStdout, line)
			// 2. Forward to Loki (non-blocking).
			client.enqueue(line)
		}
		// scanner.Err() is generally io.EOF when the pipe writer closes — ignore.
	}()

	cleanup := func() {
		// Restore os.Stdout first so any further writes go directly to the real stdout.
		os.Stdout = originalStdout
		// Closing the pipe writer causes the scanner to drain and return.
		_ = w.Close()
		readerWG.Wait()
		_ = r.Close()
		client.stop()
	}
	return cleanup, nil
}

// --- helpers ---

func (c *Config) applyDefaults() {
	if c.Environment == "" {
		c.Environment = "dev"
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 100
	}
	if c.BatchWait <= 0 {
		c.BatchWait = time.Second
	}
	if c.BufferSize <= 0 {
		c.BufferSize = 8192
	}
	if c.MaxRetries <= 0 {
		c.MaxRetries = 3
	}
	if c.RetryBaseWait <= 0 {
		c.RetryBaseWait = 500 * time.Millisecond
	}
	if c.HTTPTimeout <= 0 {
		c.HTTPTimeout = 10 * time.Second
	}
}

func (c *Config) validate() error {
	if c.AppName == "" {
		return fmt.Errorf("lokitee: AppName (or SERVICE_NAME env) is required when LokiURL is set")
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseIntPositive(s string) (int, error) {
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("not a positive integer: %q", s)
		}
		n = n*10 + int(ch-'0')
	}
	if n == 0 {
		return 0, fmt.Errorf("not a positive integer: %q", s)
	}
	return n, nil
}

// extractLevel parses the line as JSON and returns its "level" field lowercased.
// Falls back to "info" for non-JSON lines or missing level.
func extractLevel(line string) string {
	// Fast path: only attempt JSON parse if the line starts with '{'.
	trimmed := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(trimmed, "{") {
		return "info"
	}
	var probe struct {
		Level string `json:"level"`
	}
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return "info"
	}
	if probe.Level == "" {
		return "info"
	}
	lvl := strings.ToLower(probe.Level)
	switch lvl {
	case "debug", "info", "warn", "warning", "error", "fatal", "panic", "dpanic":
		if lvl == "warning" {
			return "warn"
		}
		return lvl
	default:
		return "info"
	}
}
