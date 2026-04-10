package lokitee

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// client is a minimal Loki HTTP push client. It owns a non-blocking channel,
// a background sender goroutine, and per-batch retry with exponential backoff.
//
// Design contract: enqueue() must NEVER block. If the channel is full,
// the entry is dropped and a counter is incremented. The drop count is
// flushed to stderr on stop().
type client struct {
	cfg Config

	httpClient *http.Client
	ch         chan entry
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup
	dropCount  atomic.Int64
}

type entry struct {
	timestamp time.Time
	level     string
	line      string
}

func newClient(cfg Config) *client {
	ctx, cancel := context.WithCancel(context.Background())
	return &client{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: cfg.HTTPTimeout},
		ch:         make(chan entry, cfg.BufferSize),
		ctx:        ctx,
		cancel:     cancel,
	}
}

func (c *client) start() {
	c.wg.Add(1)
	go c.run()
}

func (c *client) enqueue(line string) {
	e := entry{
		timestamp: time.Now(),
		level:     extractLevel(line),
		line:      line,
	}
	select {
	case c.ch <- e:
	default:
		c.dropCount.Add(1)
	}
}

func (c *client) stop() {
	c.cancel()
	c.wg.Wait()
	if dropped := c.dropCount.Load(); dropped > 0 {
		fmt.Fprintf(os.Stderr, "lokitee: dropped %d log lines due to backpressure\n", dropped)
	}
}

func (c *client) run() {
	defer c.wg.Done()

	ticker := time.NewTicker(c.cfg.BatchWait)
	defer ticker.Stop()

	buf := make([]entry, 0, c.cfg.BatchSize)

	flush := func() {
		if len(buf) == 0 {
			return
		}
		c.flush(buf)
		buf = buf[:0]
	}

	for {
		select {
		case e := <-c.ch:
			buf = append(buf, e)
			if len(buf) >= c.cfg.BatchSize {
				flush()
				ticker.Reset(c.cfg.BatchWait)
			}

		case <-ticker.C:
			flush()

		case <-c.ctx.Done():
			// Drain whatever is left in the channel without blocking.
			for {
				select {
				case e := <-c.ch:
					buf = append(buf, e)
				default:
					flush()
					return
				}
			}
		}
	}
}

// --- HTTP push ---

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

type lokiPushRequest struct {
	Streams []lokiStream `json:"streams"`
}

// flush groups entries by level (so each level becomes its own Loki stream)
// and posts the resulting payload with retries.
func (c *client) flush(entries []entry) {
	grouped := make(map[string][][]string, 4)
	for _, e := range entries {
		ts := strconv.FormatInt(e.timestamp.UnixNano(), 10)
		grouped[e.level] = append(grouped[e.level], []string{ts, e.line})
	}

	streams := make([]lokiStream, 0, len(grouped))
	for level, values := range grouped {
		streams = append(streams, lokiStream{
			Stream: map[string]string{
				"service":     c.cfg.AppName,
				"environment": c.cfg.Environment,
				"level":       level,
			},
			Values: values,
		})
	}

	data, err := json.Marshal(lokiPushRequest{Streams: streams})
	if err != nil {
		fmt.Fprintf(os.Stderr, "lokitee: encode batch: %v\n", err)
		return
	}

	for attempt := 0; attempt <= c.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			wait := c.cfg.RetryBaseWait * (1 << (attempt - 1))
			time.Sleep(wait)
		}
		if err = c.send(data); err == nil {
			return
		}
		fmt.Fprintf(os.Stderr, "lokitee: push attempt %d/%d failed: %v\n",
			attempt+1, c.cfg.MaxRetries+1, err)
	}
	fmt.Fprintf(os.Stderr, "lokitee: discarding batch of %d entries after %d retries\n",
		len(entries), c.cfg.MaxRetries)
}

func (c *client) send(data []byte) error {
	req, err := http.NewRequestWithContext(context.Background(),
		http.MethodPost, c.cfg.LokiURL, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("loki returned status %d", resp.StatusCode)
	}
	return nil
}
