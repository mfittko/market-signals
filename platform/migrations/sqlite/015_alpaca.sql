-- The orders of this program at the test account of Alpaca. internal/alpaca is the only writer. id is the order ID that
-- we send, and alpaca_id is the one of Alpaca. status is the text of Alpaca. Quantities and the price are plain decimals
-- as text, so they keep every digit. sent_at is NULL before the first try, and filled_at before a fill.
CREATE TABLE alpaca_orders (
  id              TEXT NOT NULL PRIMARY KEY,
  account_id      TEXT NOT NULL,
  kind            TEXT NOT NULL,
  symbol          TEXT NOT NULL,
  side            TEXT NOT NULL CHECK (side IN ('buy', 'sell')),
  quantity        TEXT NOT NULL,
  type            TEXT NOT NULL,
  time_in_force   TEXT NOT NULL,
  state           TEXT NOT NULL CHECK (state IN ('waiting', 'known', 'refused', 'expired')),
  sent_at         TIMESTAMP
    CHECK (sent_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  send_until      TIMESTAMP NOT NULL
    CHECK (send_until GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  alpaca_id       TEXT NOT NULL DEFAULT '',
  status          TEXT NOT NULL DEFAULT '',
  filled_quantity TEXT NOT NULL DEFAULT '0',
  average_price   TEXT NOT NULL DEFAULT '',
  filled_at       TIMESTAMP
    CHECK (filled_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  reason          TEXT NOT NULL DEFAULT ''
);

-- The stops after a difference between our record and the account. An open stop has no end, and it belongs to its account
-- also while that account is not connected.
CREATE TABLE alpaca_stops (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  account_id TEXT NOT NULL,
  started_at TIMESTAMP NOT NULL
    CHECK (started_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  difference TEXT NOT NULL,
  ended_at   TIMESTAMP
    CHECK (ended_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

CREATE UNIQUE INDEX alpaca_stops_one_open ON alpaca_stops(account_id) WHERE ended_at IS NULL;
