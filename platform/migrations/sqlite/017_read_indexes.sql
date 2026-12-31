-- Indexes for the reads of the status, the Desk and the chart of a bot. SQLite uses an index with a condition or an
-- expression only when the query repeats its text, so a change here or there needs both.
CREATE INDEX snapshots_late_idx ON snapshots (taken_at) WHERE source='engine' AND payload->'late' = 'true';
CREATE INDEX snapshots_paper_idx ON snapshots (idem_key, instrument, granularity)
  WHERE idem_key='paper:'||instrument||':'||granularity||':'||(payload->>'asOf');
CREATE INDEX ledger_journal_action_idx ON ledger_journal
  (action, idempotency_key, context->>'snapshotId', context->>'outcome', at);
CREATE INDEX signals_filter_idx ON signals
  (unixepoch(time) + substr(granularity, 2) * CASE substr(granularity, 1, 1) WHEN 'H' THEN 3600 ELSE 60 END, reason)
  WHERE kind = 'supertrend-flip' AND verdict IN ('alert', 'suppress', 'unfiltered')
    AND instr(COALESCE(reason, ''), 'gateway: cap_') = 0;
-- These two belong together: with only the second one, SQLite also uses it to find the newest signal.
CREATE INDEX signals_desk_idx ON signals (instrument, time, granularity, kind, signal);
CREATE INDEX signals_count_idx ON signals (instrument);
