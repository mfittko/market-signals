ALTER TABLE ledger_account ADD COLUMN peak_equity REAL;
-- Retrying a skipped bar after reset must still skip its decision.
ALTER TABLE ledger_requests ADD COLUMN mark_halted INTEGER NOT NULL DEFAULT 0 CHECK (mark_halted IN (0, 1));
