package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestScanFailureEmailConfig(t *testing.T) {
	t.Setenv("SCAN_FAILURE_EMAIL_TO", "")
	if cfg, err := scanFailureEmailConfigFromEnv(); cfg != nil || err != nil {
		t.Fatalf("disabled email config: %+v, %v", cfg, err)
	}
	t.Setenv("SCAN_FAILURE_EMAIL_TO", "owner@example.com")
	t.Setenv("SCAN_FAILURE_EMAIL_FROM", "")
	if _, err := scanFailureEmailConfigFromEnv(); err == nil {
		t.Fatal("incomplete email config was accepted")
	}
	t.Setenv("SCAN_FAILURE_EMAIL_FROM", "door@example.com")
	t.Setenv("SMTP_HOST", "mail.example.com")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_USERNAME", "door@example.com")
	t.Setenv("SMTP_PASSWORD", "secret")
	t.Setenv("DASHBOARD_BASE_URL", "https://sentinel.example.com/")
	cfg, err := scanFailureEmailConfigFromEnv()
	if err != nil || cfg.historyURL != "https://sentinel.example.com/events" {
		t.Fatalf("valid email config: %+v, %v", cfg, err)
	}
	t.Setenv("SCAN_FAILURE_EMAIL_TO", "one@example.com, two@example.com")
	if _, err := scanFailureEmailConfigFromEnv(); err == nil {
		t.Fatal("multiple recipients were accepted")
	}
}

func TestFormatScanFailureEmail(t *testing.T) {
	cfg := scanFailureEmailConfig{from: "door@example.com", to: "owner@example.com", historyURL: "https://sentinel.example.com/events"}
	email := scanFailureEmail{id: "event-id", deviceID: "pi5\r\nBcc: bad@example.com", recordedAt: time.Date(2026, 11, 30, 8, 15, 0, 0, time.UTC)}
	message := formatScanFailureEmail(cfg, email)
	for _, want := range []string{"To: owner@example.com\r\n", "Time: 2026-11-30T08:15:00Z", "Device: pi5  Bcc: bad@example.com", "Event ID: event-id", "Access History: https://sentinel.example.com/events"} {
		if !strings.Contains(message, want) {
			t.Fatalf("email missing %q: %q", want, message)
		}
	}
	if strings.Contains(message, "\r\nBcc:") {
		t.Fatal("device ID injected an email header")
	}
}

func TestScanFailureEmailRequiresSTARTTLS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		_, _ = fmt.Fprint(conn, "220 local SMTP\r\n")
		_, _ = bufio.NewReader(conn).ReadString('\n')
		_, _ = fmt.Fprint(conn, "250 local\r\n")
	}()
	cfg := scanFailureEmailConfig{host: "127.0.0.1", port: fmt.Sprint(listener.Addr().(*net.TCPAddr).Port)}
	err = sendScanFailureEmail(context.Background(), cfg, scanFailureEmail{})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("SMTP without STARTTLS was accepted: %v", err)
	}
	<-done
}

func TestScanFailureEmailDelivery(t *testing.T) {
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
	schema := fmt.Sprintf("scan_failure_email_test_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{schema}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+identifier); err != nil {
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
	if _, err = pool.Exec(ctx, `CREATE TABLE events (
		id uuid PRIMARY KEY, source text NOT NULL, kind text NOT NULL, payload jsonb NOT NULL,
		recorded_at timestamptz NOT NULL, received_at timestamptz NOT NULL DEFAULT now(),
		scan_failure_email_attempted_at timestamptz, scan_failure_email_sent_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	a := &App{db: pool, prefix: "test-prefix"}
	id1, id2 := newUUID(), newUUID()
	publish := func(id, kind string) {
		a.handleEvent("test-prefix/door/access/event", []byte(fmt.Sprintf(`{"id":%q,"kind":%q,"recorded_at":"2026-11-30T08:15:00Z","device_id":"pi5-gateway","simulated":true}`, id, kind)))
	}
	publish(id1, "scan_failed")
	publish(id1, "scan_failed")
	attempts := map[string]int{}
	send := func(_ context.Context, _ scanFailureEmailConfig, email scanFailureEmail) error {
		attempts[email.id]++
		if email.deviceID != "pi5-gateway" {
			t.Errorf("wrong device: %q", email.deviceID)
		}
		if email.id == id1 && attempts[id1] == 1 {
			return errors.New("SMTP unavailable")
		}
		return nil
	}
	if err = a.processScanFailureEmail(ctx, scanFailureEmailConfig{}, send); err == nil {
		t.Fatal("failed SMTP attempt was not reported")
	}
	if err = a.processScanFailureEmail(ctx, scanFailureEmailConfig{}, send); err != nil || attempts[id1] != 1 {
		t.Fatalf("retry happened before 60 seconds: %v, %+v", err, attempts)
	}
	publish(id2, "scan_failed")
	publish(newUUID(), "lockout")
	if err = a.processScanFailureEmail(ctx, scanFailureEmailConfig{}, send); err != nil || attempts[id2] != 1 {
		t.Fatalf("second scan was not emailed: %v, %+v", err, attempts)
	}
	if _, err = pool.Exec(ctx, `UPDATE events SET scan_failure_email_attempted_at=now()-interval '61 seconds' WHERE id=$1`, id1); err != nil {
		t.Fatal(err)
	}
	if err = a.processScanFailureEmail(ctx, scanFailureEmailConfig{}, send); err != nil || attempts[id1] != 2 {
		t.Fatalf("failed scan was not retried: %v, %+v", err, attempts)
	}
	publish(id1, "scan_failed")
	if err = a.processScanFailureEmail(ctx, scanFailureEmailConfig{}, send); err != nil || len(attempts) != 2 || attempts[id1] != 2 || attempts[id2] != 1 {
		t.Fatalf("duplicate or unrelated event sent an email: %v, %+v", err, attempts)
	}
	var sent int
	if err = pool.QueryRow(ctx, `SELECT COUNT(*) FROM events WHERE scan_failure_email_sent_at IS NOT NULL`).Scan(&sent); err != nil || sent != 2 {
		t.Fatalf("wrong delivery state: count=%d, err=%v", sent, err)
	}
}
