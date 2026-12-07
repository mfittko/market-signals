-- The news cache, the provider state and the provider observations, with the Node columns and keys.
-- news_provider_state.requests_used is a lifetime count and is the provider budget; an instrument '*' row holds key-wide state.
CREATE TABLE news (
  instrument TEXT NOT NULL,
  source     TEXT NOT NULL,
  title      TEXT NOT NULL,
  time       TIMESTAMP
    CHECK (time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  summary    TEXT,
  url        TEXT NOT NULL,
  tone       REAL,
  themes     TEXT,
  escalation INTEGER NOT NULL DEFAULT 0,
  fetched_at TIMESTAMP NOT NULL
    CHECK (fetched_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  provider   TEXT,
  UNIQUE (instrument, url)
);

CREATE TABLE news_provider_state (
  provider        TEXT NOT NULL,
  instrument      TEXT NOT NULL,
  last_attempt_at TIMESTAMP
    CHECK (last_attempt_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  last_success_at TIMESTAMP
    CHECK (last_success_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  disabled_reason TEXT,
  disabled_until  TIMESTAMP
    CHECK (disabled_until GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  requests_used   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (provider, instrument)
);

-- Append-only provenance: first_seen_at keeps the first sighting of an item by a provider.
CREATE TABLE news_provider_observations (
  instrument       TEXT NOT NULL,
  provider         TEXT NOT NULL,
  provider_item_id TEXT NOT NULL,
  canonical_url    TEXT,
  normalized_title TEXT,
  publisher        TEXT,
  source_uri       TEXT,
  event_uri        TEXT,
  published_at     TIMESTAMP
    CHECK (published_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  first_seen_at    TIMESTAMP NOT NULL
    CHECK (first_seen_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z'),
  is_duplicate     INTEGER,
  sentiment        REAL,
  PRIMARY KEY (instrument, provider, provider_item_id)
);
