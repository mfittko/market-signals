-- The second factor of the console login, one row for each login name. secret is the key of the authenticator in base32,
-- and empty until its setup is complete. session_key signs the sessions together with the password. recovery_hash is the
-- SHA-256 value of the recovery code in hex. last_step is the time step of the last accepted code. wrong_codes counts the
-- wrong codes since first_wrong_at. internal/api/factor.go is the only writer.
CREATE TABLE login_factors (
  user           TEXT NOT NULL PRIMARY KEY,
  secret         TEXT NOT NULL DEFAULT '',
  session_key    TEXT NOT NULL DEFAULT '',
  recovery_hash  TEXT NOT NULL,
  last_step      INTEGER NOT NULL DEFAULT 0,
  wrong_codes    INTEGER NOT NULL DEFAULT 0,
  first_wrong_at TIMESTAMP
    CHECK (first_wrong_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);

-- The passkeys, which no program reads or writes yet. The replacement of the row of a login name removes its passkeys.
CREATE TABLE login_passkeys (
  id         TEXT NOT NULL PRIMARY KEY,
  user       TEXT NOT NULL REFERENCES login_factors(user) ON DELETE CASCADE,
  host       TEXT NOT NULL,
  public_key TEXT NOT NULL,
  created_at TIMESTAMP NOT NULL
    CHECK (created_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]:[0-9][0-9].[0-9][0-9][0-9][0-9][0-9][0-9]Z')
);
