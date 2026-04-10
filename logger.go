package logger

import (
	"fmt"
	"os"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// New creates a new *zap.Logger with console output and optional Loki push.
// Returns the logger, a cleanup function that must be called on shutdown, and any error.
func New(cfg Config) (*zap.Logger, func(), error) {
	cfg, err := loadConfig(cfg)
	if err != nil {
		return nil, nil, err
	}

	level, err := parseLevel(cfg.Level)
	if err != nil {
		return nil, nil, err
	}

	consoleCore, err := newConsoleCore(cfg, level)
	if err != nil {
		return nil, nil, err
	}

	cleanup := func() {}
	var core zapcore.Core

	if cfg.lokiEnabled() {
		client := newLokiClient(cfg)
		lokiCore := newLokiCore(client, cfg, level)
		core = zapcore.NewTee(consoleCore, lokiCore)
		cleanup = func() {
			client.stop()
		}
	} else {
		core = consoleCore
	}

	opts := []zap.Option{zap.AddCaller()}
	if cfg.CallerSkip > 0 {
		opts = append(opts, zap.AddCallerSkip(cfg.CallerSkip))
	}
	if cfg.Development {
		opts = append(opts, zap.Development())
	}

	return zap.New(core, opts...), cleanup, nil
}

func parseLevel(s string) (zapcore.Level, error) {
	var lvl zapcore.Level
	if err := lvl.UnmarshalText([]byte(strings.ToLower(s))); err != nil {
		return lvl, fmt.Errorf("logger: invalid level %q: %w", s, err)
	}
	return lvl, nil
}

func newConsoleCore(cfg Config, level zapcore.Level) (zapcore.Core, error) {
	var encoder zapcore.Encoder
	if cfg.Development {
		encoderCfg := zap.NewDevelopmentEncoderConfig()
		encoder = zapcore.NewConsoleEncoder(encoderCfg)
	} else {
		encoderCfg := zap.NewProductionEncoderConfig()
		encoderCfg.EncodeTime = zapcore.ISO8601TimeEncoder
		encoder = zapcore.NewJSONEncoder(encoderCfg)
	}

	ws, err := openOutput(cfg.LocalOutput)
	if err != nil {
		return nil, err
	}

	return zapcore.NewCore(encoder, ws, level), nil
}

func openOutput(target string) (zapcore.WriteSyncer, error) {
	switch strings.ToLower(target) {
	case "stdout", "":
		return zapcore.AddSync(os.Stdout), nil
	case "stderr":
		return zapcore.AddSync(os.Stderr), nil
	default:
		f, err := os.OpenFile(target, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
		if err != nil {
			return nil, fmt.Errorf("logger: failed to open output file %q: %w", target, err)
		}
		return zapcore.AddSync(f), nil
	}
}
