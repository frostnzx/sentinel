ALTER TABLE events ADD COLUMN IF NOT EXISTS scan_failure_email_attempted_at timestamptz;
ALTER TABLE events ADD COLUMN IF NOT EXISTS scan_failure_email_sent_at timestamptz;

CREATE INDEX IF NOT EXISTS events_pending_scan_failure_email
  ON events (received_at)
  WHERE source = 'gateway' AND kind = 'scan_failed' AND scan_failure_email_sent_at IS NULL;
