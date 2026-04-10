//go:build integration

package logger

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

const lokiBaseURL = "http://localhost:3100"
const lokiPushURL = lokiBaseURL + "/loki/api/v1/push"

func TestIntegrationEndToEnd(t *testing.T) {
	if !lokiHealthy(t) {
		t.Skip("Loki not available at " + lokiBaseURL)
	}

	app := fmt.Sprintf("inttest-%d", time.Now().UnixNano())
	lokiEnabled := true

	log, cleanup, err := New(Config{
		AppName:       app,
		Env:           "test",
		LokiEnabled:   &lokiEnabled,
		LokiURL:       lokiPushURL,
		LokiBatchSize: 5,
		LokiBatchWait: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 10; i++ {
		log.Info("integration test log",
			zap.Int("index", i),
			zap.String("order_id", fmt.Sprintf("ORD-%d", i)),
		)
	}

	cleanup()

	// wait for Loki to index
	time.Sleep(2 * time.Second)

	lines := queryLoki(t, fmt.Sprintf(`{app=%q}`, app), 10)
	if len(lines) != 10 {
		t.Errorf("expected 10 log lines from Loki, got %d", len(lines))
	}

	for _, line := range lines {
		if !strings.Contains(line, "integration test log") {
			t.Errorf("unexpected log line: %s", line)
		}
		if !strings.Contains(line, "ORD-") {
			t.Errorf("log line should contain order_id in body: %s", line)
		}
	}
}

func TestIntegrationLabelsCorrect(t *testing.T) {
	if !lokiHealthy(t) {
		t.Skip("Loki not available at " + lokiBaseURL)
	}

	app := fmt.Sprintf("labeltest-%d", time.Now().UnixNano())
	lokiEnabled := true

	log, cleanup, err := New(Config{
		AppName:     app,
		Env:         "staging",
		LokiEnabled: &lokiEnabled,
		LokiURL:     lokiPushURL,
		LokiLabels:  map[string]string{"region": "sg"},
		LokiBatchSize: 1,
		LokiBatchWait: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	log.Error("label check", zap.String("user_id", "U-9527"))
	cleanup()

	time.Sleep(2 * time.Second)

	// query by all expected labels
	lines := queryLoki(t, fmt.Sprintf(`{app=%q, env="staging", level="error", region="sg"}`, app), 1)
	if len(lines) != 1 {
		t.Errorf("expected 1 log line with correct labels, got %d", len(lines))
	}

	if len(lines) > 0 {
		// user_id should be in log body, not as a label
		if !strings.Contains(lines[0], "U-9527") {
			t.Errorf("user_id should be in log body: %s", lines[0])
		}
	}
}

func TestIntegrationLokiDownRecovery(t *testing.T) {
	if !lokiHealthy(t) {
		t.Skip("Loki not available at " + lokiBaseURL)
	}

	app := fmt.Sprintf("recovery-%d", time.Now().UnixNano())
	lokiEnabled := true

	// use a bad URL first to simulate Loki being down
	log, cleanup, err := New(Config{
		AppName:           app,
		Env:               "test",
		LokiEnabled:       &lokiEnabled,
		LokiURL:           "http://localhost:19999/loki/api/v1/push", // wrong port
		LokiBatchSize:     1,
		LokiBatchWait:     50 * time.Millisecond,
		LokiMaxRetries:    0,
		LokiRetryBaseWait: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	// these logs will be lost (Loki unreachable)
	log.Info("lost log 1")
	log.Info("lost log 2")

	time.Sleep(200 * time.Millisecond)
	cleanup()

	// now create a new logger pointing at real Loki
	log2, cleanup2, err := New(Config{
		AppName:       app,
		Env:           "test",
		LokiEnabled:   &lokiEnabled,
		LokiURL:       lokiPushURL,
		LokiBatchSize: 1,
		LokiBatchWait: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	log2.Info("recovered log")
	cleanup2()

	time.Sleep(2 * time.Second)

	lines := queryLoki(t, fmt.Sprintf(`{app=%q}`, app), 10)
	found := false
	for _, l := range lines {
		if strings.Contains(l, "recovered log") {
			found = true
		}
	}
	if !found {
		t.Error("expected 'recovered log' to be present after Loki recovery")
	}
}

// --- helpers ---

func lokiHealthy(t *testing.T) bool {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(lokiBaseURL + "/ready")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

type lokiQueryResponse struct {
	Data struct {
		Result []struct {
			Values [][]string `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func queryLoki(t *testing.T, query string, limit int) []string {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}

	url := fmt.Sprintf("%s/loki/api/v1/query_range?query=%s&limit=%d&since=5m",
		lokiBaseURL,
		http.QueryEscape(query),
		limit,
	)

	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("failed to query Loki: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read Loki response: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Loki query returned %d: %s", resp.StatusCode, string(body))
	}

	var result lokiQueryResponse
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("failed to parse Loki response: %v", err)
	}

	var lines []string
	for _, stream := range result.Data.Result {
		for _, v := range stream.Values {
			if len(v) >= 2 {
				lines = append(lines, v[1])
			}
		}
	}
	return lines
}
