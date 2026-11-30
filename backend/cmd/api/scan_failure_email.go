package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type scanFailureEmailConfig struct {
	host, port, username, password, from, to, historyURL string
}

type scanFailureEmail struct {
	id, deviceID string
	recordedAt   time.Time
}

func scanFailureEmailConfigFromEnv() (*scanFailureEmailConfig, error) {
	to := strings.TrimSpace(os.Getenv("SCAN_FAILURE_EMAIL_TO"))
	if to == "" {
		return nil, nil
	}
	base := strings.TrimSpace(os.Getenv("DASHBOARD_BASE_URL"))
	cfg := &scanFailureEmailConfig{
		host: strings.TrimSpace(os.Getenv("SMTP_HOST")), port: env("SMTP_PORT", "587"),
		username: os.Getenv("SMTP_USERNAME"), password: os.Getenv("SMTP_PASSWORD"),
		from: strings.TrimSpace(os.Getenv("SCAN_FAILURE_EMAIL_FROM")), to: to,
	}
	if cfg.host == "" || cfg.username == "" || cfg.password == "" || cfg.from == "" || base == "" {
		return nil, errors.New("SCAN_FAILURE_EMAIL_TO requires SMTP_HOST, SMTP_USERNAME, SMTP_PASSWORD, SCAN_FAILURE_EMAIL_FROM, and DASHBOARD_BASE_URL")
	}
	for _, address := range []string{cfg.from, cfg.to} {
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address {
			return nil, errors.New("scan failure sender and recipient must each be one plain email address")
		}
	}
	port, err := strconv.Atoi(cfg.port)
	if err != nil || port < 1 || port > 65535 || strings.ContainsAny(cfg.host, "\r\n") {
		return nil, errors.New("SMTP_HOST or SMTP_PORT is invalid")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("DASHBOARD_BASE_URL must be an HTTP or HTTPS base URL")
	}
	cfg.historyURL = strings.TrimRight(base, "/") + "/events"
	return cfg, nil
}

func (a *App) scanFailureEmailWorker(ctx context.Context, cfg scanFailureEmailConfig) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := a.processScanFailureEmail(ctx, cfg, sendScanFailureEmail); err != nil && ctx.Err() == nil {
			log.Printf("scan failure email worker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) processScanFailureEmail(ctx context.Context, cfg scanFailureEmailConfig, send func(context.Context, scanFailureEmailConfig, scanFailureEmail) error) error {
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var email scanFailureEmail
	var payload []byte
	err = tx.QueryRow(ctx, `SELECT id::text,payload,recorded_at FROM events
		WHERE source='gateway' AND kind='scan_failed' AND scan_failure_email_sent_at IS NULL
		AND (scan_failure_email_attempted_at IS NULL OR scan_failure_email_attempted_at <= now()-interval '60 seconds')
		ORDER BY received_at FOR UPDATE SKIP LOCKED LIMIT 1`).Scan(&email.id, &payload, &email.recordedAt)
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
		return fmt.Errorf("decode scan failure event %s: %w", email.id, err)
	}
	email.deviceID = event.DeviceID
	sendErr := send(ctx, cfg, email)
	if sendErr == nil {
		_, err = tx.Exec(ctx, `UPDATE events SET scan_failure_email_attempted_at=now(),scan_failure_email_sent_at=now() WHERE id=$1`, email.id)
	} else {
		_, err = tx.Exec(ctx, `UPDATE events SET scan_failure_email_attempted_at=now() WHERE id=$1`, email.id)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	if sendErr != nil {
		return fmt.Errorf("send scan failure email for %s: %w", email.id, sendErr)
	}
	return nil
}

func sendScanFailureEmail(ctx context.Context, cfg scanFailureEmailConfig, email scanFailureEmail) error {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(cfg.host, cfg.port))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	client, err := smtp.NewClient(conn, cfg.host)
	if err != nil {
		return err
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); !ok {
		return errors.New("SMTP server does not support STARTTLS")
	}
	if err = client.StartTLS(&tls.Config{ServerName: cfg.host, MinVersion: tls.VersionTLS12}); err != nil {
		return err
	}
	if err = client.Auth(smtp.PlainAuth("", cfg.username, cfg.password, cfg.host)); err != nil {
		return err
	}
	if err = client.Mail(cfg.from); err != nil {
		return err
	}
	if err = client.Rcpt(cfg.to); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = writer.Write([]byte(formatScanFailureEmail(cfg, email))); err != nil {
		_ = writer.Close()
		return err
	}
	return writer.Close()
}

func formatScanFailureEmail(cfg scanFailureEmailConfig, email scanFailureEmail) string {
	return fmt.Sprintf("From: %s\r\nTo: %s\r\nDate: %s\r\nSubject: Sentinel: failed face scan\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nA face scan was rejected.\r\n\r\nTime: %s\r\nDevice: %s\r\nEvent ID: %s\r\nAccess History: %s\r\n",
		cfg.from, cfg.to, time.Now().UTC().Format(time.RFC1123Z), email.recordedAt.UTC().Format(time.RFC3339),
		strings.NewReplacer("\r", " ", "\n", " ").Replace(email.deviceID), email.id, cfg.historyURL)
}
