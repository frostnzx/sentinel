package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestScanFailureNtfyTopic(t *testing.T) {
	t.Setenv("NTFY_TOPIC", "")
	if topic, err := scanFailureNtfyTopicFromEnv(); topic != "" || err != nil {
		t.Fatalf("empty topic: %q %v", topic, err)
	}
	t.Setenv("NTFY_TOPIC", "smart-sentinel-9dfafc")
	if topic, err := scanFailureNtfyTopicFromEnv(); topic != "smart-sentinel-9dfafc" || err != nil {
		t.Fatalf("configured topic: %q %v", topic, err)
	}
	t.Setenv("NTFY_TOPIC", "../other-topic")
	if _, err := scanFailureNtfyTopicFromEnv(); err == nil {
		t.Fatal("invalid topic was accepted")
	}
}

func TestLockoutMessageWithoutDeviceID(t *testing.T) {
	alert := scanFailureNotification{recordedAt: time.Date(2026, 12, 1, 11, 1, 17, 0, time.UTC)}
	if got := scanFailureNtfyMessage(alert); got != "Three failed attempts on door-01 at 2026-12-01 11:01:17 UTC" {
		t.Fatalf("missing device ID: %q", got)
	}
}

func TestPublishScanFailureNtfy(t *testing.T) {
	alert := scanFailureNotification{id: newUUID(), deviceID: "pi5-gateway", recordedAt: time.Date(2026, 11, 30, 8, 15, 0, 0, time.UTC)}
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Title") != "Door lockout" || r.URL.Path != "/smart-sentinel-9dfafc" {
			t.Errorf("wrong ntfy headers or topic: %+v", r)
		}
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		switch requests {
		case 1:
			if r.Method != http.MethodPost || !strings.Contains(body.String(), "Three failed attempts on pi5-gateway at 2026-11-30 08:15:00 UTC") {
				t.Errorf("wrong text alert: %s %q", r.Method, body.String())
			}
		case 2:
			if r.Method != http.MethodPut || r.Header.Get("Filename") != "lockout-"+alert.id+".jpg" || r.Header.Get("Message") == "" || body.String() != "small image" {
				t.Errorf("wrong photo alert: %s %q %+v", r.Method, body.String(), r.Header)
			}
		case 3:
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		case 4:
			if r.Method != http.MethodPost {
				t.Errorf("413 did not fall back to text: %s", r.Method)
			}
		case 5:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	client := server.Client()
	endpoint := server.URL + "/smart-sentinel-9dfafc"
	if err := publishScanFailureNtfy(context.Background(), client, endpoint, alert); err != nil {
		t.Fatal(err)
	}
	alert.photo, alert.contentType = []byte("small image"), "image/jpeg"
	if err := publishScanFailureNtfy(context.Background(), client, endpoint, alert); err != nil {
		t.Fatal(err)
	}
	if err := publishScanFailureNtfy(context.Background(), client, endpoint, alert); err != nil {
		t.Fatal(err)
	}
	alert.photo = nil
	if err := publishScanFailureNtfy(context.Background(), client, endpoint, alert); err == nil {
		t.Fatal("ntfy failure was ignored")
	}
	if requests != 5 {
		t.Fatalf("expected five requests, got %d", requests)
	}
}

func TestNtfyPhotoCompression(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 1000, 1000))
	random := rand.New(rand.NewSource(1))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(random.Intn(256)), byte(random.Intn(256)), byte(random.Intn(256)), 255
	}
	var original bytes.Buffer
	if err := png.Encode(&original, img); err != nil {
		t.Fatal(err)
	}
	if original.Len() <= ntfyPhotoLimit {
		t.Fatal("test PNG did not exceed ntfy limit")
	}
	compressed, mime := ntfyPhoto(original.Bytes(), "image/png")
	if mime != "image/jpeg" || len(compressed) == 0 || len(compressed) > ntfyPhotoLimit {
		t.Fatalf("large photo was not compressed: %s, %d bytes", mime, len(compressed))
	}
	if photo, _ := ntfyPhoto(bytes.Repeat([]byte("bad"), ntfyPhotoLimit+1), "image/png"); len(photo) != 0 {
		t.Fatal("uncompressible photo was attached")
	}
	if _, _, err := image.Decode(bytes.NewReader(compressed)); err != nil {
		t.Fatalf("compressed image is not decodable: %v", err)
	}
}

func TestScanFailureNtfyDelivery(t *testing.T) {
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
	schema := fmt.Sprintf("scan_failure_ntfy_test_%d", time.Now().UnixNano())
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
		recorded_at timestamptz NOT NULL, received_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `CREATE TABLE visitor_photos (
		id uuid PRIMARY KEY, event_id uuid UNIQUE NOT NULL, content_type text NOT NULL,
		image bytea NOT NULL, created_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	a := &App{db: pool, prefix: "test-prefix"}
	publish := func(id, kind string) {
		a.handleEvent("test-prefix/door/access/event", []byte(fmt.Sprintf(`{"id":%q,"kind":%q,"recorded_at":"2026-11-30T08:15:00Z","device_id":"pi5-gateway"}`, id, kind)))
	}
	oldID := newUUID()
	publish(oldID, "scan_failed")
	applyMigration := func(name string) {
		t.Helper()
		data, readErr := os.ReadFile("../../migrations/" + name)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, statement := range strings.Split(string(data), ";") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, execErr := pool.Exec(ctx, statement); execErr != nil {
				t.Fatalf("%s: %v", name, execErr)
			}
		}
	}
	applyMigration("007_scan_failure_email.sql")
	applyMigration("008_scan_failure_notification.sql")
	applyMigration("007_scan_failure_email.sql")
	applyMigration("008_scan_failure_notification.sql")
	var oldSent time.Time
	if err = pool.QueryRow(ctx, `SELECT scan_failure_notification_sent_at FROM events WHERE id=$1`, oldID).Scan(&oldSent); err != nil || oldSent.IsZero() {
		t.Fatalf("old event was not marked handled: %v", err)
	}
	id1, id2, id3 := newUUID(), newUUID(), newUUID()
	if _, err = pool.Exec(ctx, `INSERT INTO visitor_photos(id,event_id,content_type,image) VALUES($1,$2,'image/jpeg',$3)`, newUUID(), id1, []byte("photo one")); err != nil {
		t.Fatal(err)
	}
	publish(newUUID(), "scan_failed")
	publish(newUUID(), "scan_failed")
	publish(id1, "lockout")
	publish(id1, "lockout")
	publish(id2, "lockout")
	publish(id3, "lockout")
	applyMigration("007_scan_failure_email.sql")
	applyMigration("008_scan_failure_notification.sql")
	applyMigration("009_lockout_notification.sql")
	applyMigration("009_lockout_notification.sql")
	attempts := map[string]int{}
	send := func(_ context.Context, _ string, alert scanFailureNotification) error {
		attempts[alert.id]++
		if alert.id == id1 && string(alert.photo) != "photo one" {
			t.Errorf("photo-first event lost its photo")
		}
		if alert.id == id2 && string(alert.photo) != "photo two" {
			t.Errorf("event-first event lost its photo")
		}
		if alert.id == id3 && len(alert.photo) != 0 {
			t.Errorf("text fallback had a photo")
		}
		if alert.id == id2 && attempts[id2] == 1 {
			return errors.New("ntfy unavailable")
		}
		return nil
	}
	process := func() error { return a.processScanFailureNtfy(ctx, "topic", send) }
	if err = process(); err != nil || attempts[id1] != 1 {
		t.Fatalf("photo-first event: %v, %+v", err, attempts)
	}
	if err = process(); err != nil || len(attempts) != 1 {
		t.Fatalf("event without photo sent early: %v, %+v", err, attempts)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO visitor_photos(id,event_id,content_type,image) VALUES($1,$2,'image/jpeg',$3)`, newUUID(), id2, []byte("photo two")); err != nil {
		t.Fatal(err)
	}
	if err = process(); err == nil || attempts[id2] != 1 {
		t.Fatalf("ntfy failure was not recorded: %v, %+v", err, attempts)
	}
	if err = process(); err != nil || attempts[id2] != 1 {
		t.Fatalf("retry happened too early: %v, %+v", err, attempts)
	}
	if _, err = pool.Exec(ctx, `UPDATE events SET scan_failure_notification_attempted_at=now()-interval '61 seconds' WHERE id=$1`, id2); err != nil {
		t.Fatal(err)
	}
	if err = process(); err != nil || attempts[id2] != 2 {
		t.Fatalf("failed notification was not retried: %v, %+v", err, attempts)
	}
	if _, err = pool.Exec(ctx, `UPDATE events SET received_at=now()-interval '16 seconds' WHERE id=$1`, id3); err != nil {
		t.Fatal(err)
	}
	if err = process(); err != nil || attempts[id3] != 1 {
		t.Fatalf("text fallback was not sent: %v, %+v", err, attempts)
	}
	if err = process(); err != nil || len(attempts) != 3 || attempts[id1] != 1 {
		t.Fatalf("duplicate or non-lockout alert sent: %v, %+v", err, attempts)
	}
}
