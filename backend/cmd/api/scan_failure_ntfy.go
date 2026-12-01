package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const ntfyPhotoDirectLimit = 500_000
const ntfyPhotoLimit = 1_900_000 // Leave room below ntfy.sh's 2 MB attachment limit.

type scanFailureNotification struct {
	id, deviceID, contentType string
	recordedAt                time.Time
	photo                     []byte
}

func scanFailureNtfyTopicFromEnv() (string, error) {
	topic := strings.TrimSpace(os.Getenv("NTFY_TOPIC"))
	if topic == "" {
		return "", nil
	}
	if len(topic) > 64 || strings.IndexFunc(topic, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_')
	}) >= 0 {
		return "", errors.New("NTFY_TOPIC must be 1-64 letters, numbers, hyphens, or underscores")
	}
	return topic, nil
}

func (a *App) scanFailureNtfyWorker(ctx context.Context, topic string) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := a.processScanFailureNtfy(ctx, topic, sendScanFailureNtfy); err != nil && ctx.Err() == nil {
			log.Printf("lockout ntfy worker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) processScanFailureNtfy(ctx context.Context, topic string, send func(context.Context, string, scanFailureNotification) error) error {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var alert scanFailureNotification
	var payload []byte
	var contentType *string
	err = tx.QueryRow(ctx, `SELECT e.id::text,e.payload,e.recorded_at,p.content_type,p.image
		FROM events e LEFT JOIN visitor_photos p ON p.event_id=e.id AND p.created_at>now()-interval '30 days'
		WHERE e.source='gateway' AND e.kind='lockout' AND e.scan_failure_notification_sent_at IS NULL
		AND (e.scan_failure_notification_attempted_at IS NULL OR e.scan_failure_notification_attempted_at <= now()-interval '60 seconds')
		AND (p.id IS NOT NULL OR e.received_at <= now()-interval '15 seconds')
		ORDER BY e.received_at FOR UPDATE OF e SKIP LOCKED LIMIT 1`).Scan(&alert.id, &payload, &alert.recordedAt, &contentType, &alert.photo)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var event struct {
		DeviceID string `json:"device_id"`
	}
	if err = json.Unmarshal(payload, &event); err != nil {
		return fmt.Errorf("decode lockout %s: %w", alert.id, err)
	}
	alert.deviceID = event.DeviceID
	if contentType != nil {
		alert.contentType = *contentType
	}
	sendErr := send(ctx, topic, alert)
	if sendErr == nil {
		_, err = tx.Exec(ctx, `UPDATE events SET scan_failure_notification_attempted_at=now(),scan_failure_notification_sent_at=now() WHERE id=$1`, alert.id)
	} else {
		_, err = tx.Exec(ctx, `UPDATE events SET scan_failure_notification_attempted_at=now() WHERE id=$1`, alert.id)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if sendErr != nil {
		return fmt.Errorf("send lockout %s to ntfy: %w", alert.id, sendErr)
	}
	return nil
}

func sendScanFailureNtfy(ctx context.Context, topic string, alert scanFailureNotification) error {
	client := &http.Client{Timeout: 45 * time.Second}
	return publishScanFailureNtfy(ctx, client, "https://ntfy.sh/"+topic, alert)
}

func publishScanFailureNtfy(ctx context.Context, client *http.Client, endpoint string, alert scanFailureNotification) error {
	message := scanFailureNtfyMessage(alert)
	if photo, mime := ntfyPhoto(alert.photo, alert.contentType); len(photo) > 0 {
		ext := ".jpg"
		if mime == "image/png" {
			ext = ".png"
		}
		status, err := ntfyRequest(ctx, client, endpoint, http.MethodPut, photo, map[string]string{
			"Content-Type": mime, "Filename": "lockout-" + alert.id + ext,
			"Title": "Door lockout", "Message": message,
		})
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 {
			return nil
		}
		if status != http.StatusRequestEntityTooLarge {
			return fmt.Errorf("ntfy returned HTTP %d", status)
		}
	}
	status, err := ntfyRequest(ctx, client, endpoint, http.MethodPost, []byte(message), map[string]string{
		"Content-Type": "text/plain; charset=utf-8", "Title": "Door lockout",
	})
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("ntfy returned HTTP %d", status)
	}
	return nil
}

func ntfyRequest(ctx context.Context, client *http.Client, endpoint, method string, body []byte, headers map[string]string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, nil
}

func scanFailureNtfyMessage(alert scanFailureNotification) string {
	device := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(alert.deviceID))
	if device == "" {
		device = "door-01"
	}
	runes := []rune(device)
	if len(runes) > 100 {
		device = string(runes[:100])
	}
	return fmt.Sprintf("Three failed attempts on %s at %s UTC", device, alert.recordedAt.UTC().Format("2006-01-02 15:04:05"))
}

func ntfyPhoto(data []byte, mime string) ([]byte, string) {
	if len(data) == 0 || (mime != "image/jpeg" && mime != "image/png") {
		return nil, ""
	}
	if len(data) <= ntfyPhotoDirectLimit {
		return data, mime
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || int64(config.Width)*int64(config.Height) > 20_000_000 {
		return nil, ""
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ""
	}
	if mime == "image/png" {
		white := image.NewRGBA(decoded.Bounds())
		draw.Draw(white, white.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
		draw.Draw(white, white.Bounds(), decoded, decoded.Bounds().Min, draw.Over)
		decoded = white
	}
	var compressed bytes.Buffer
	if jpeg.Encode(&compressed, decoded, &jpeg.Options{Quality: 70}) != nil || compressed.Len() > ntfyPhotoLimit {
		return nil, ""
	}
	return compressed.Bytes(), "image/jpeg"
}
