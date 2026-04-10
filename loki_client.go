package logger

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

type lokiClient struct {
	url           string
	username      string
	password      string
	tenantID      string
	batchSize     int
	batchWait     time.Duration
	maxRetries    int
	retryBaseWait time.Duration

	httpClient *http.Client
	ch         chan logEntry
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	dropCount  atomic.Int64
}

func newLokiClient(cfg Config) *lokiClient {
	ctx, cancel := context.WithCancel(context.Background())

	c := &lokiClient{
		url:           cfg.LokiURL,
		username:      cfg.LokiUsername,
		password:      cfg.LokiPassword,
		tenantID:      cfg.LokiTenantID,
		batchSize:     cfg.LokiBatchSize,
		batchWait:     cfg.LokiBatchWait,
		maxRetries:    cfg.LokiMaxRetries,
		retryBaseWait: cfg.LokiRetryBaseWait,
		httpClient:    &http.Client{Timeout: 10 * time.Second},
		ch:            make(chan logEntry, cfg.LokiBatchSize*2),
		cancel:        cancel,
	}

	c.wg.Add(1)
	go c.run(ctx)
	return c
}

func (c *lokiClient) log(entry logEntry) {
	select {
	case c.ch <- entry:
	default:
		c.dropCount.Add(1)
	}
}

func (c *lokiClient) stop() {
	c.cancel()
	c.wg.Wait()
}

func (c *lokiClient) run(ctx context.Context) {
	defer c.wg.Done()

	ticker := time.NewTicker(c.batchWait)
	defer ticker.Stop()

	buf := newBatch()

	for {
		select {
		case entry, ok := <-c.ch:
			if !ok {
				// channel closed, should not happen in normal flow
				if buf.len() > 0 {
					c.flush(buf)
				}
				return
			}
			buf.add(entry)
			if buf.len() >= c.batchSize {
				c.flush(buf)
				buf.reset()
				ticker.Reset(c.batchWait)
			}

		case <-ticker.C:
			if buf.len() > 0 {
				c.flush(buf)
				buf.reset()
			}

		case <-ctx.Done():
			// drain remaining entries from channel
			close(c.ch)
			for entry := range c.ch {
				buf.add(entry)
			}
			if buf.len() > 0 {
				c.flush(buf)
			}
			if dropped := c.dropCount.Load(); dropped > 0 {
				fmt.Fprintf(os.Stderr, "logger: dropped %d log entries due to backpressure\n", dropped)
			}
			return
		}
	}
}

func (c *lokiClient) flush(buf *batch) {
	data, err := buf.encode()
	if err != nil {
		fmt.Fprintf(os.Stderr, "logger: failed to encode batch: %v\n", err)
		return
	}

	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			wait := c.retryBaseWait * (1 << (attempt - 1))
			time.Sleep(wait)
		}

		err = c.send(data)
		if err == nil {
			return
		}
		fmt.Fprintf(os.Stderr, "logger: loki push attempt %d/%d failed: %v\n", attempt+1, c.maxRetries+1, err)
	}

	fmt.Fprintf(os.Stderr, "logger: discarding batch of %d entries after %d retries\n", buf.len(), c.maxRetries)
}

func (c *lokiClient) send(data []byte) error {
	req, err := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if c.username != "" || c.password != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	if c.tenantID != "" {
		req.Header.Set("X-Scope-OrgID", c.tenantID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()
	// must read body fully for connection reuse
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("loki returned status %d", resp.StatusCode)
	}
	return nil
}
