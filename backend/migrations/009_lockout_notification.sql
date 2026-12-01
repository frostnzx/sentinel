-- Keep the existing notification timestamps so alerts already sent stay deduplicated.
DROP INDEX IF EXISTS events_pending_scan_failure_notification;
CREATE INDEX IF NOT EXISTS events_pending_lockout_notification
  ON events (received_at)
  WHERE source = 'gateway' AND kind = 'lockout' AND scan_failure_notification_sent_at IS NULL;
DROP INDEX IF EXISTS events_latest_access_attempt;
CREATE INDEX IF NOT EXISTS events_latest_access_outcome
  ON events (received_at DESC, id DESC)
  WHERE source = 'gateway' AND kind IN ('denied','spoof','granted','lockout');
