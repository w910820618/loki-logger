package logger

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// --- config tests ---

func TestConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(Config{AppName: "test-app", LokiURL: "http://localhost:3100/loki/api/v1/push"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != "dev" {
		t.Errorf("expected Env=dev, got %q", cfg.Env)
	}
	if cfg.Level != "info" {
		t.Errorf("expected Level=info, got %q", cfg.Level)
	}
	if cfg.LokiBatchSize != 100 {
		t.Errorf("expected LokiBatchSize=100, got %d", cfg.LokiBatchSize)
	}
	if cfg.LokiBatchWait != time.Second {
		t.Errorf("expected LokiBatchWait=1s, got %v", cfg.LokiBatchWait)
	}
	if cfg.LocalOutput != "stdout" {
		t.Errorf("expected LocalOutput=stdout, got %q", cfg.LocalOutput)
	}
}

func TestConfigEnvOverride(t *testing.T) {
	os.Setenv("LOG_LOKI_URL", "http://env-loki:3100/loki/api/v1/push")
	defer os.Unsetenv("LOG_LOKI_URL")

	cfg, err := loadConfig(Config{AppName: "test-app"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LokiURL != "http://env-loki:3100/loki/api/v1/push" {
		t.Errorf("expected LokiURL from env, got %q", cfg.LokiURL)
	}
}

func TestConfigAppNameRequired(t *testing.T) {
	_, err := loadConfig(Config{})
	if err == nil {
		t.Fatal("expected error for empty AppName")
	}
	if !strings.Contains(err.Error(), "AppName") {
		t.Errorf("expected AppName error, got: %v", err)
	}
}

func TestConfigLokiURLRequiredWhenEnabled(t *testing.T) {
	_, err := loadConfig(Config{AppName: "test"})
	if err == nil {
		t.Fatal("expected error for empty LokiURL when Loki enabled")
	}
	if !strings.Contains(err.Error(), "LokiURL") {
		t.Errorf("expected LokiURL error, got: %v", err)
	}
}

func TestConfigInvalidLevel(t *testing.T) {
	_, err := loadConfig(Config{AppName: "test", LokiURL: "http://x", Level: "invalid"})
	if err == nil {
		t.Fatal("expected error for invalid level")
	}
}

// --- label tests ---

func TestHighCardinalityBlocked(t *testing.T) {
	ls := buildLabels("app", "dev", "info", map[string]string{
		"user_id":  "123",
		"region":   "sg",
		"order_id": "ORD-1",
	})
	if _, ok := ls.labels["user_id"]; ok {
		t.Error("user_id should be blocked")
	}
	if _, ok := ls.labels["order_id"]; ok {
		t.Error("order_id should be blocked")
	}
	if ls.labels["region"] != "sg" {
		t.Error("region should be allowed")
	}
}

func TestLabelsKeyStable(t *testing.T) {
	k1 := labelsKey(map[string]string{"b": "2", "a": "1", "c": "3"})
	k2 := labelsKey(map[string]string{"c": "3", "a": "1", "b": "2"})
	if k1 != k2 {
		t.Errorf("keys should be stable regardless of order: %q vs %q", k1, k2)
	}
}

// --- batch tests ---

func TestBatchEncode(t *testing.T) {
	b := newBatch()
	now := time.Now()
	b.add(logEntry{
		labels:    buildLabels("myapp", "prod", "info", nil),
		line:      `{"msg":"hello"}`,
		timestamp: now,
	})
	b.add(logEntry{
		labels:    buildLabels("myapp", "prod", "error", nil),
		line:      `{"msg":"fail"}`,
		timestamp: now.Add(time.Millisecond),
	})

	data, err := b.encode()
	if err != nil {
		t.Fatal(err)
	}

	var req lokiPushRequest
	if err := json.Unmarshal(data, &req); err != nil {
		t.Fatal(err)
	}
	if len(req.Streams) != 2 {
		t.Errorf("expected 2 streams (info+error), got %d", len(req.Streams))
	}
}

// --- loki_client tests ---

func TestBatchSizeFlush(t *testing.T) {
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req lokiPushRequest
		json.Unmarshal(body, &req)
		for _, s := range req.Streams {
			received.Add(int32(len(s.Values)))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := Config{
		AppName:        "test",
		Env:            "test",
		LokiURL:        srv.URL,
		LokiBatchSize:  10,
		LokiBatchWait:  10 * time.Second, // long wait so only batch size triggers
		LokiMaxRetries: 0,
	}
	cfg.applyDefaults()

	client := newLokiClient(cfg)
	ls := buildLabels("test", "test", "info", nil)

	for i := 0; i < 10; i++ {
		client.log(logEntry{labels: ls, line: `{"msg":"test"}`, timestamp: time.Now()})
	}

	time.Sleep(200 * time.Millisecond)
	client.stop()

	if received.Load() != 10 {
		t.Errorf("expected 10 entries flushed, got %d", received.Load())
	}
}

func TestBatchWaitFlush(t *testing.T) {
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req lokiPushRequest
		json.Unmarshal(body, &req)
		for _, s := range req.Streams {
			received.Add(int32(len(s.Values)))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := Config{
		AppName:        "test",
		Env:            "test",
		LokiURL:        srv.URL,
		LokiBatchSize:  1000, // large batch so only timer triggers
		LokiBatchWait:  100 * time.Millisecond,
		LokiMaxRetries: 0,
	}
	cfg.applyDefaults()

	client := newLokiClient(cfg)
	ls := buildLabels("test", "test", "info", nil)

	for i := 0; i < 3; i++ {
		client.log(logEntry{labels: ls, line: `{"msg":"test"}`, timestamp: time.Now()})
	}

	time.Sleep(300 * time.Millisecond)
	client.stop()

	if received.Load() != 3 {
		t.Errorf("expected 3 entries flushed by timer, got %d", received.Load())
	}
}

func TestRetryOnFailure(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := Config{
		AppName:           "test",
		Env:               "test",
		LokiURL:           srv.URL,
		LokiBatchSize:     1,
		LokiBatchWait:     10 * time.Millisecond,
		LokiMaxRetries:    3,
		LokiRetryBaseWait: 10 * time.Millisecond,
	}
	cfg.applyDefaults()

	client := newLokiClient(cfg)
	ls := buildLabels("test", "test", "info", nil)
	client.log(logEntry{labels: ls, line: `{"msg":"test"}`, timestamp: time.Now()})

	time.Sleep(500 * time.Millisecond)
	client.stop()

	if attempts.Load() < 3 {
		t.Errorf("expected at least 3 attempts, got %d", attempts.Load())
	}
}

func TestRetryExhaustedNoFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := Config{
		AppName:           "test",
		Env:               "test",
		LokiURL:           srv.URL,
		LokiBatchSize:     1,
		LokiBatchWait:     10 * time.Millisecond,
		LokiMaxRetries:    1,
		LokiRetryBaseWait: 10 * time.Millisecond,
	}
	cfg.applyDefaults()

	client := newLokiClient(cfg)
	ls := buildLabels("test", "test", "info", nil)
	client.log(logEntry{labels: ls, line: `{"msg":"test"}`, timestamp: time.Now()})

	time.Sleep(200 * time.Millisecond)
	// should not panic
	client.stop()
}

func TestChannelBackpressureNonBlocking(t *testing.T) {
	// server that never responds quickly
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Second)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := Config{
		AppName:       "test",
		Env:           "test",
		LokiURL:       srv.URL,
		LokiBatchSize: 1, // tiny channel: capacity = 1*2 = 2
		LokiBatchWait: time.Hour,
		LokiMaxRetries: 0,
	}
	cfg.applyDefaults()

	client := newLokiClient(cfg)
	ls := buildLabels("test", "test", "info", nil)

	// should not block even when writing way more than channel capacity
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			client.log(logEntry{labels: ls, line: `{"msg":"test"}`, timestamp: time.Now()})
		}
		close(done)
	}()

	select {
	case <-done:
		// ok, non-blocking
	case <-time.After(2 * time.Second):
		t.Fatal("log() blocked under backpressure")
	}

	client.stop()
}

func TestGracefulShutdownFlush(t *testing.T) {
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req lokiPushRequest
		json.Unmarshal(body, &req)
		for _, s := range req.Streams {
			received.Add(int32(len(s.Values)))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	cfg := Config{
		AppName:        "test",
		Env:            "test",
		LokiURL:        srv.URL,
		LokiBatchSize:  1000, // won't trigger by size
		LokiBatchWait:  time.Hour, // won't trigger by timer
		LokiMaxRetries: 0,
	}
	cfg.applyDefaults()

	client := newLokiClient(cfg)
	ls := buildLabels("test", "test", "info", nil)

	for i := 0; i < 5; i++ {
		client.log(logEntry{labels: ls, line: `{"msg":"test"}`, timestamp: time.Now()})
	}

	// stop should flush the 5 buffered entries
	client.stop()

	if received.Load() != 5 {
		t.Errorf("expected 5 entries flushed on shutdown, got %d", received.Load())
	}
}

// --- loki_core tests ---

func TestLokiCoreWriteEncoding(t *testing.T) {
	var received []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req lokiPushRequest
		json.Unmarshal(body, &req)
		mu.Lock()
		for _, s := range req.Streams {
			for _, v := range s.Values {
				received = append(received, v[1])
			}
		}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	lokiEnabled := true
	log, cleanup, err := New(Config{
		AppName:        "core-test",
		Env:            "test",
		LokiEnabled:    &lokiEnabled,
		LokiURL:        srv.URL,
		LokiBatchSize:  1,
		LokiBatchWait:  50 * time.Millisecond,
		LokiMaxRetries: 0,
	})
	if err != nil {
		t.Fatal(err)
	}

	log.Info("hello world",
		zap.String("order_id", "ORD-123"),
		zap.Float64("amount", 99.9),
		zap.Int("count", 42),
	)

	time.Sleep(200 * time.Millisecond)
	cleanup()

	mu.Lock()
	defer mu.Unlock()

	if len(received) == 0 {
		t.Fatal("expected at least one log line")
	}

	line := received[0]
	if !strings.Contains(line, "hello world") {
		t.Errorf("log line should contain message, got: %s", line)
	}
	if !strings.Contains(line, "ORD-123") {
		t.Errorf("log line should contain order_id in body, got: %s", line)
	}
	if !strings.Contains(line, "99.9") {
		t.Errorf("log line should contain amount, got: %s", line)
	}
}

func TestDisabledLokiNoHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("should not receive any HTTP request when Loki is disabled")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	lokiEnabled := false
	log, cleanup, err := New(Config{
		AppName:     "test",
		LokiEnabled: &lokiEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}

	log.Info("this should only go to console")
	cleanup()
}

// --- logger entry point tests ---

func TestNewReturnsUsableLogger(t *testing.T) {
	lokiEnabled := false
	log, cleanup, err := New(Config{
		AppName:     "test-app",
		Development: true,
		LokiEnabled: &lokiEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// should not panic
	log.Info("test message", zap.String("key", "value"))
	log.Warn("warning message")
	log.Error("error message")
}

func TestNewWithCore(t *testing.T) {
	lokiEnabled := false
	log, cleanup, err := New(Config{
		AppName:     "test",
		LokiEnabled: &lokiEnabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	// With should return a new logger with additional context
	child := log.With(zap.String("component", "auth"))
	child.Info("child logger works")
}

func TestLokiCoreWithImmutable(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req lokiPushRequest
		json.Unmarshal(body, &req)
		mu.Lock()
		for _, s := range req.Streams {
			for _, v := range s.Values {
				lines = append(lines, v[1])
			}
		}
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	lokiEnabled := true
	log, cleanup, err := New(Config{
		AppName:        "immut-test",
		Env:            "test",
		LokiEnabled:    &lokiEnabled,
		LokiURL:        srv.URL,
		LokiBatchSize:  10,
		LokiBatchWait:  50 * time.Millisecond,
		LokiMaxRetries: 0,
	})
	if err != nil {
		t.Fatal(err)
	}

	parent := log.With(zap.String("component", "auth"))
	child := parent.With(zap.String("sub", "login"))

	parent.Info("parent msg")
	child.Info("child msg")

	time.Sleep(200 * time.Millisecond)
	cleanup()

	mu.Lock()
	defer mu.Unlock()

	// parent should not have "sub" field, child should have both
	for _, l := range lines {
		if strings.Contains(l, "parent msg") && strings.Contains(l, "login") {
			t.Error("parent logger should not have child's 'sub' field")
		}
		if strings.Contains(l, "child msg") && !strings.Contains(l, "auth") {
			t.Error("child logger should have parent's 'component' field")
		}
	}
}

func TestLokiCoreLevel(t *testing.T) {
	core := &lokiCore{level: zapcore.WarnLevel}
	if core.Enabled(zapcore.InfoLevel) {
		t.Error("info should not be enabled when level is warn")
	}
	if !core.Enabled(zapcore.WarnLevel) {
		t.Error("warn should be enabled when level is warn")
	}
	if !core.Enabled(zapcore.ErrorLevel) {
		t.Error("error should be enabled when level is warn")
	}
}
