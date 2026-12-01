package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDecodeAccessAttempt(t *testing.T) {
	when := time.Date(2026, 12, 1, 10, 34, 8, 0, time.UTC)
	for _, test := range []struct {
		kind, payload string
		want          int
	}{
		{"scan_failed", `{"attempts":1}`, 1},
		{"scan_failed", `{"attempts":2}`, 2},
		{"lockout", `{"attempts":3}`, 3},
		{"attempt_reset", `{"attempts":0}`, 0},
		{"scan_failed", `{}`, -1},
		{"scan_failed", `{"attempts":3}`, -1},
		{"lockout", `{"attempts":2}`, -1},
		{"attempt_reset", `{"attempts":1}`, -1},
		{"lockout", `{"attempts":"3"}`, -1},
	} {
		got := decodeAccessAttempt(test.kind, json.RawMessage(test.payload), when)
		if test.want == -1 && got == nil {
			continue
		}
		if got == nil || got.Attempts != test.want || string(got.Kind) != test.kind || !got.RecordedAt.Equal(when) {
			t.Errorf("%s %s: got %+v, want %d", test.kind, test.payload, got, test.want)
		}
	}
}
