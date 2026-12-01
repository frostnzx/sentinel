package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestManualUnlockResetsAttempts(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL to run the PostgreSQL integration test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("manual_unlock_test_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+identifier+" CASCADE")
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `CREATE TABLE events (
		id uuid PRIMARY KEY, source text NOT NULL, kind text NOT NULL, payload jsonb NOT NULL,
		recorded_at timestamptz NOT NULL, received_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	client := &commandMQTT{connected: true, confirmed: true}
	a := &App{db: pool, mqtt: client, prefix: "test-prefix"}
	check := func(want int, wantKind string) {
		t.Helper()
		got, err := a.latestAttempt(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if wantKind == "" {
			if got != nil {
				t.Fatalf("want 0/0, got %+v", got)
			}
		} else if got == nil || got.Attempts != want || string(got.Kind) != wantKind {
			t.Fatalf("want %d/3 %s, got %+v", want, wantKind, got)
		}
	}
	insert := func(kind string, receivedAt time.Time) {
		t.Helper()
		_, err := pool.Exec(ctx, `INSERT INTO events(id,source,kind,payload,recorded_at,received_at) VALUES($1,'gateway',$2,'{}',$3,$3)`, newUUID(), kind, receivedAt)
		if err != nil {
			t.Fatal(err)
		}
	}
	check(0, "")
	base := time.Now().UTC().Add(-time.Minute)
	insert("denied", base)
	insert("spoof", base.Add(time.Second))
	check(2, "spoof")
	insert("lockout", base.Add(2*time.Second))
	insert("granted", base.Add(3*time.Second))
	check(3, "lockout")
	request := httptest.NewRequest(http.MethodPost, "/api/v1/devices/door-01/commands", strings.NewReader(`{"action":"unlock"}`))
	response := httptest.NewRecorder()
	a.createCommand(response, request)
	if response.Code != http.StatusAccepted || client.published != 1 {
		t.Fatalf("unlock: status=%d publishes=%d body=%s", response.Code, client.published, response.Body.String())
	}
	check(0, "")
	insert("denied", time.Now().UTC().Add(time.Second))
	check(1, "denied")
	client.confirmed = false
	request = httptest.NewRequest(http.MethodPost, "/api/v1/devices/door-01/commands", strings.NewReader(`{"action":"unlock"}`))
	response = httptest.NewRecorder()
	a.createCommand(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed publish: status=%d body=%s", response.Code, response.Body.String())
	}
	check(1, "denied")
}
