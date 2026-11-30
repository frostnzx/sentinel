ALTER TABLE events ADD COLUMN IF NOT EXISTS scan_failure_notification_attempted_at timestamptz;
ALTER TABLE events ADD COLUMN IF NOT EXISTS scan_failure_notification_sent_at timestamptz DEFAULT now();
ALTER TABLE events ALTER COLUMN scan_failure_notification_sent_at DROP DEFAULT;

DROP INDEX IF EXISTS events_pending_scan_failure_email;
ALTER TABLE events DROP COLUMN IF EXISTS scan_failure_email_attempted_at;
ALTER TABLE events DROP COLUMN IF EXISTS scan_failure_email_sent_at;

CREATE INDEX IF NOT EXISTS events_pending_scan_failure_notification
  ON events (received_at)
  WHERE source = 'gateway' AND kind = 'scan_failed' AND scan_failure_notification_sent_at IS NULL;
