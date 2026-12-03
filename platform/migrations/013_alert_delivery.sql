-- One delivery row per alert and adapter. platform/internal/alert is the only writer: Enqueue inserts a pending
-- row inside the alert producer's transaction, and the api dispatcher claims and finishes it. next_attempt_at is
-- both the retry time and the claim lease: a claim moves it 30 seconds ahead, so a row whose dispatcher died
-- mid-send is due again after the lease. attempts counts claims and fences status writes.
CREATE TABLE alert_deliveries (
  alert_id        text NOT NULL CHECK (alert_id <> ''),
  adapter         text NOT NULL CHECK (adapter <> ''),
  event           jsonb NOT NULL,
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
  attempts        integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  next_attempt_at timestamptz NOT NULL DEFAULT now(),
  last_error      text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (alert_id, adapter)
);
