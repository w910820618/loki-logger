package logger

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

var highCardinalityBlacklist = map[string]bool{
	"user_id":    true,
	"request_id": true,
	"trace_id":   true,
	"ip":         true,
	"order_id":   true,
	"session_id": true,
	"token":      true,
	"email":      true,
}

type labelSet struct {
	labels map[string]string
	key    string
}

func buildLabels(app, env, level string, extra map[string]string) labelSet {
	labels := map[string]string{
		"app":   app,
		"env":   env,
		"level": level,
	}

	for k, v := range extra {
		if highCardinalityBlacklist[k] {
			fmt.Fprintf(os.Stderr, "logger: WARNING skipping high-cardinality label %q\n", k)
			continue
		}
		labels[k] = v
	}

	return labelSet{
		labels: labels,
		key:    labelsKey(labels),
	}
}

func labelsKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
	}
	return b.String()
}
