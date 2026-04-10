package logger

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all configuration for the logger.
type Config struct {
	// AppName is the application name, used as the "app" Loki label. Required.
	AppName string
	// Env is the environment name (e.g. "dev", "staging", "prod"), used as the "env" Loki label.
	Env string
	// Level is the minimum log level (debug/info/warn/error). Default: "info".
	Level string

	// LokiEnabled controls whether logs are pushed to Loki. Default: true.
	LokiEnabled *bool
	// LokiURL is the full Loki push endpoint URL (e.g. "http://loki:3100/loki/api/v1/push").
	LokiURL string
	// LokiUsername is the Basic Auth username for Loki (optional).
	LokiUsername string
	// LokiPassword is the Basic Auth password for Loki (optional).
	LokiPassword string
	// LokiTenantID is the multi-tenant ID sent via X-Scope-OrgID header (optional).
	LokiTenantID string
	// LokiLabels are additional static labels sent to Loki (optional).
	LokiLabels map[string]string
	// LokiBatchSize is the number of log entries per batch. Default: 100.
	LokiBatchSize int
	// LokiBatchWait is the maximum time to wait before flushing a batch. Default: 1s.
	LokiBatchWait time.Duration
	// LokiMaxRetries is the maximum number of retry attempts on push failure. Default: 3.
	LokiMaxRetries int
	// LokiRetryBaseWait is the base wait time for exponential backoff. Default: 500ms.
	LokiRetryBaseWait time.Duration

	// LocalOutput is the local output target: "stdout", "stderr", or a file path. Default: "stdout".
	LocalOutput string
	// CallerSkip is the number of stack frames to skip for caller info. Default: 0.
	CallerSkip int
	// Development enables development mode (console encoding + debug level). Default: false.
	Development bool
}

func (c *Config) lokiEnabled() bool {
	if c.LokiEnabled == nil {
		return true
	}
	return *c.LokiEnabled
}

func (c *Config) applyDefaults() {
	if c.Env == "" {
		c.Env = "dev"
	}
	if c.Level == "" {
		c.Level = "info"
	}
	if c.LokiBatchSize <= 0 {
		c.LokiBatchSize = 100
	}
	if c.LokiBatchWait <= 0 {
		c.LokiBatchWait = time.Second
	}
	if c.LokiMaxRetries <= 0 {
		c.LokiMaxRetries = 3
	}
	if c.LokiRetryBaseWait <= 0 {
		c.LokiRetryBaseWait = 500 * time.Millisecond
	}
	if c.LocalOutput == "" {
		c.LocalOutput = "stdout"
	}
}

func (c *Config) applyEnvOverrides() {
	if v := os.Getenv("LOG_APP_NAME"); v != "" && c.AppName == "" {
		c.AppName = v
	}
	if v := os.Getenv("LOG_ENV"); v != "" && c.Env == "" {
		c.Env = v
	}
	if v := os.Getenv("LOG_LEVEL"); v != "" && c.Level == "" {
		c.Level = v
	}
	if v := os.Getenv("LOG_LOKI_URL"); v != "" && c.LokiURL == "" {
		c.LokiURL = v
	}
	if v := os.Getenv("LOG_LOKI_USERNAME"); v != "" && c.LokiUsername == "" {
		c.LokiUsername = v
	}
	if v := os.Getenv("LOG_LOKI_PASSWORD"); v != "" && c.LokiPassword == "" {
		c.LokiPassword = v
	}
	if v := os.Getenv("LOG_LOKI_TENANT_ID"); v != "" && c.LokiTenantID == "" {
		c.LokiTenantID = v
	}
	if v := os.Getenv("LOG_LOKI_BATCH_SIZE"); v != "" && c.LokiBatchSize == 0 {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.LokiBatchSize = n
		}
	}
	if v := os.Getenv("LOG_LOKI_BATCH_WAIT"); v != "" && c.LokiBatchWait == 0 {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			c.LokiBatchWait = d
		}
	}
	if v := os.Getenv("LOG_LOCAL_OUTPUT"); v != "" && c.LocalOutput == "" {
		c.LocalOutput = v
	}
}

var validLevels = map[string]bool{
	"debug": true,
	"info":  true,
	"warn":  true,
	"error": true,
	"fatal": true,
}

func (c *Config) validate() error {
	if c.AppName == "" {
		return fmt.Errorf("logger: AppName is required")
	}
	if !validLevels[strings.ToLower(c.Level)] {
		return fmt.Errorf("logger: invalid level %q, must be one of: debug, info, warn, error, fatal", c.Level)
	}
	if c.lokiEnabled() && c.LokiURL == "" {
		return fmt.Errorf("logger: LokiURL is required when Loki is enabled")
	}
	return nil
}

func loadConfig(cfg Config) (Config, error) {
	cfg.applyEnvOverrides()
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}
