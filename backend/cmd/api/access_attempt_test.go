package main

import (
	"testing"
	"time"
)

func TestCountAccessAttempts(t *testing.T) {
	if got := countAccessAttempts(nil, nil); got != nil {
		t.Fatalf("no events: got %+v", got)
	}
	base := time.Date(2026, 12, 1, 11, 0, 21, 0, time.UTC)
	newestFirst := []accessOutcome{}
	var lockedAt *time.Time
	for i, step := range []struct {
		kind string
		want int
	}{
		{"denied", 1},
		{"denied", 2},
		{"granted", 0},
		{"denied", 1},
		{"denied", 2},
		{"granted", 0},
		{"denied", 1},
		{"spoof", 2},
		{"lockout", 3},
		{"denied", 3},
		{"granted", 3},
	} {
		when := base.Add(time.Duration(i) * 7 * time.Second)
		if step.kind == "lockout" {
			lockedAt = &when
		}
		newestFirst = append([]accessOutcome{{kind: step.kind, recordedAt: when}}, newestFirst...)
		window := newestFirst
		if len(window) > 3 {
			window = window[:3]
		}
		got := countAccessAttempts(window, lockedAt)
		wantKind, wantTime := step.kind, when
		if lockedAt != nil {
			wantKind, wantTime = "lockout", *lockedAt
		}
		if got == nil || got.Attempts != step.want || string(got.Kind) != wantKind || !got.RecordedAt.Equal(wantTime) {
			t.Fatalf("event %d (%s): got %+v, want %d", i+1, step.kind, got, step.want)
		}
	}
	if got := countAccessAttempts(nil, nil); got != nil {
		t.Fatalf("after manual unlock: got %+v", got)
	}
	got := countAccessAttempts([]accessOutcome{{kind: "denied", recordedAt: base.Add(time.Minute)}}, nil)
	if got == nil || got.Attempts != 1 {
		t.Fatalf("first attempt after manual unlock: %+v", got)
	}
}
