package logger

import (
	"fmt"
	"os"

	"go.uber.org/zap/buffer"
	"go.uber.org/zap/zapcore"
)

type lokiCore struct {
	client     *lokiClient
	app        string
	env        string
	extraLabel map[string]string
	fields     []zapcore.Field
	level      zapcore.Level
	enc        zapcore.Encoder
}

func newLokiCore(client *lokiClient, cfg Config, level zapcore.Level) *lokiCore {
	encoderCfg := zapcore.EncoderConfig{
		TimeKey:        "ts",
		LevelKey:       "level",
		NameKey:        "logger",
		CallerKey:      "caller",
		MessageKey:     "msg",
		StacktraceKey:  "stacktrace",
		LineEnding:     zapcore.DefaultLineEnding,
		EncodeLevel:    zapcore.LowercaseLevelEncoder,
		EncodeTime:     zapcore.ISO8601TimeEncoder,
		EncodeDuration: zapcore.MillisDurationEncoder,
		EncodeCaller:   zapcore.ShortCallerEncoder,
	}

	return &lokiCore{
		client:     client,
		app:        cfg.AppName,
		env:        cfg.Env,
		extraLabel: cfg.LokiLabels,
		level:      level,
		enc:        zapcore.NewJSONEncoder(encoderCfg),
	}
}

func (c *lokiCore) Enabled(level zapcore.Level) bool {
	return level >= c.level
}

func (c *lokiCore) With(fields []zapcore.Field) zapcore.Core {
	clone := &lokiCore{
		client:     c.client,
		app:        c.app,
		env:        c.env,
		extraLabel: c.extraLabel,
		level:      c.level,
		enc:        c.enc.Clone(),
	}

	// append existing + new fields
	clone.fields = make([]zapcore.Field, len(c.fields), len(c.fields)+len(fields))
	copy(clone.fields, c.fields)
	clone.fields = append(clone.fields, fields...)

	// also add fields to the encoder clone for encoding
	for _, f := range fields {
		f.AddTo(clone.enc)
	}

	return clone
}

func (c *lokiCore) Check(entry zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(entry.Level) {
		return ce.AddCore(entry, c)
	}
	return ce
}

func (c *lokiCore) Write(entry zapcore.Entry, fields []zapcore.Field) error {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "logger: panic in LokiCore.Write: %v\n", r)
		}
	}()

	// clone the encoder for this write (encoder is not concurrency-safe)
	enc := c.enc.Clone()
	buf, err := enc.EncodeEntry(entry, fields)
	if err != nil {
		fmt.Fprintf(os.Stderr, "logger: failed to encode entry: %v\n", err)
		return nil
	}
	defer buf.Free()

	line := trimNewline(buf)
	ls := buildLabels(c.app, c.env, entry.Level.String(), c.extraLabel)

	c.client.log(logEntry{
		labels:    ls,
		line:      line,
		timestamp: entry.Time,
	})

	return nil
}

func (c *lokiCore) Sync() error {
	c.client.stop()
	return nil
}

func trimNewline(buf *buffer.Buffer) string {
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return string(b)
}

// ensure lokiCore implements zapcore.Core
var _ zapcore.Core = (*lokiCore)(nil)

