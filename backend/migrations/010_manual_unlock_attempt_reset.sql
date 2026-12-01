CREATE INDEX IF NOT EXISTS events_manual_unlock_received
  ON events (received_at DESC, id DESC)
  WHERE source = 'manual' AND kind = 'unlock';
