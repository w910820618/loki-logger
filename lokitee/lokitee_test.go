package lokitee

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeLoki collects every push payload it receives.
type fakeLoki struct {
	server *httptest.Server
	mu     sync.Mutex
	pushes []lokiPushRequest
	delay  time.Duration
	hits   atomic.Int64
}

func newFakeLoki() *fakeLoki {
	f := &fakeLoki{}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if f.delay > 0 {
			time.Sleep(f.delay)
		}
		body, _ := io.ReadAll(r.Body)
		var req lokiPushRequest
		_ = json.Unmarshal(body, &req)
		f.mu.Lock()
		f.pushes = append(f.pushes, req)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	return f
}

func (f *fakeLoki) close() { f.server.Close() }

func (f *fakeLoki) all() []lokiPushRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]lokiPushRequest, len(f.pushes))
	copy(out, f.pushes)
	return out
}

func (f *fakeLoki) totalEntries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.pushes {
		for _, s := range p.Streams {
			n += len(s.Values)
		}
	}
	return n
}

// --- tests ---

func TestStdoutTee_NoopWhenLokiURLEmpty(t *testing.T) {
	cleanup, err := StdoutTee(Config{LokiURL: ""})
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if cleanup == nil {
		t.Fatal("expected non-nil cleanup")
	}
	cleanup() // must not panic
}

func TestStdoutTee_RequiresAppName(t *testing.T) {
	_, err := StdoutTee(Config{LokiURL: "http://loki/loki/api/v1/push"})
	if err == nil {
		t.Fatal("expected error when AppName is missing")
	}
}

func TestStdoutTee_PushesJSONLineToLoki(t *testing.T) {
	loki := newFakeLoki()
	defer loki.close()

	cleanup, err := StdoutTee(Config{
		AppName:   "test-svc",
		LokiURL:   loki.server.URL,
		BatchSize: 1, // flush immediately
		BatchWait: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("StdoutTee: %v", err)
	}

	fmt.Println(`{"level":"error","msg":"db down"}`)
	// Allow the goroutine to drain
	time.Sleep(150 * time.Millisecond)
	cleanup()

	pushes := loki.all()
	if len(pushes) == 0 {
		t.Fatal("expected at least one push to Loki")
	}
	found := false
	for _, p := range pushes {
		for _, s := range p.Streams {
			if s.Stream["service"] != "test-svc" {
				t.Errorf("expected service=test-svc, got %q", s.Stream["service"])
			}
			if s.Stream["level"] == "error" {
				found = true
			}
		}
	}
	if !found {
		t.Error("expected a stream with level=error")
	}
}

func TestStdoutTee_FallsBackToInfoForPlainText(t *testing.T) {
	loki := newFakeLoki()
	defer loki.close()

	cleanup, err := StdoutTee(Config{
		AppName:   "test-svc",
		LokiURL:   loki.server.URL,
		BatchSize: 1,
		BatchWait: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	fmt.Println("not json at all")
	time.Sleep(150 * time.Millisecond)
	cleanup()

	gotInfo := false
	for _, p := range loki.all() {
		for _, s := range p.Streams {
			if s.Stream["level"] == "info" {
				gotInfo = true
			}
		}
	}
	if !gotInfo {
		t.Error("expected plain text to be classified as level=info")
	}
}

func TestStdoutTee_MirrorsToOriginalStdout(t *testing.T) {
	// Capture original stdout into a temp file BEFORE starting the tee.
	tmp, err := os.CreateTemp("", "lokitee-mirror-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())

	origStdout := os.Stdout
	os.Stdout = tmp
	defer func() { os.Stdout = origStdout }()

	loki := newFakeLoki()
	defer loki.close()

	cleanup, err := StdoutTee(Config{
		AppName:   "test-svc",
		LokiURL:   loki.server.URL,
		BatchSize: 1,
		BatchWait: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	fmt.Println("hello mirror")
	time.Sleep(150 * time.Millisecond)
	cleanup()

	_ = tmp.Sync()
	_, _ = tmp.Seek(0, 0)
	data, _ := io.ReadAll(tmp)
	if !strings.Contains(string(data), "hello mirror") {
		t.Errorf("expected mirror to original stdout, got %q", string(data))
	}
}

func TestExtractLevel(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`{"level":"ERROR","msg":"x"}`, "error"},
		{`{"level":"warning"}`, "warn"},
		{`{"level":"DEBUG"}`, "debug"},
		{`{"level":"info"}`, "info"},
		{`{"level":""}`, "info"},
		{`{"msg":"no level"}`, "info"},
		{`plain text`, "info"},
		{`  {"level":"warn"}`, "warn"},
		{`{"level":"unknown"}`, "info"},
	}
	for _, tc := range cases {
		if got := extractLevel(tc.in); got != tc.want {
			t.Errorf("extractLevel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClient_BackpressureDropsRatherThanBlocks(t *testing.T) {
	loki := newFakeLoki()
	defer loki.close()
	loki.delay = 200 * time.Millisecond // make pushes slow

	cfg := Config{
		AppName:    "test-svc",
		LokiURL:    loki.server.URL,
		BatchSize:  10,
		BatchWait:  500 * time.Millisecond,
		BufferSize: 5, // tiny buffer
	}
	cfg.applyDefaults()
	c := newClient(cfg)
	c.start()

	// Hammer the client well past its buffer capacity.
	for i := 0; i < 1000; i++ {
		c.enqueue(`{"level":"info","msg":"flood"}`)
	}
	c.stop()

	if c.dropCount.Load() == 0 {
		t.Error("expected some entries to be dropped under backpressure")
	}
}
