package logger

import (
	"encoding/json"
	"strconv"
	"time"
)

type logEntry struct {
	labels    labelSet
	line      string
	timestamp time.Time
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

type lokiPushRequest struct {
	Streams []lokiStream `json:"streams"`
}

type batch struct {
	entries []logEntry
}

func newBatch() *batch {
	return &batch{}
}

func (b *batch) add(entry logEntry) {
	b.entries = append(b.entries, entry)
}

func (b *batch) len() int {
	return len(b.entries)
}

func (b *batch) reset() {
	b.entries = b.entries[:0]
}

func (b *batch) encode() ([]byte, error) {
	grouped := make(map[string]*lokiStream)

	for _, e := range b.entries {
		s, ok := grouped[e.labels.key]
		if !ok {
			s = &lokiStream{
				Stream: e.labels.labels,
			}
			grouped[e.labels.key] = s
		}
		ts := strconv.FormatInt(e.timestamp.UnixNano(), 10)
		s.Values = append(s.Values, []string{ts, e.line})
	}

	streams := make([]lokiStream, 0, len(grouped))
	for _, s := range grouped {
		streams = append(streams, *s)
	}

	return json.Marshal(lokiPushRequest{Streams: streams})
}
