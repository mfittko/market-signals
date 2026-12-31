package api

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"modernc.org/sqlite/vfs"

	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

// pageFS serves a database file from memory and counts the pages that SQLite reads.
type pageFS struct {
	fstest.MapFS
	pages *atomic.Int64
}

func (f pageFS) Open(name string) (fs.File, error) {
	file, err := f.MapFS.Open(name)
	if err != nil {
		return nil, err
	}
	return pageFile{file, file.(io.Seeker), f.pages}, nil
}

type pageFile struct {
	fs.File
	io.Seeker
	pages *atomic.Int64
}

func (f pageFile) Read(p []byte) (int, error) {
	if len(p) == 4096 { // the shorter reads are parts of the file header
		f.pages.Add(1)
	}
	return f.File.Read(p)
}

// pageRows are the rows of the page test: 60 pairs with 500 candles each in the order of their arrival, 28,885 signals,
// 184 snapshots of 6 KB with one decision each, 2,982 journal rows and 86 runs.
var pageRows = []string{
	`CREATE TABLE n (i INTEGER PRIMARY KEY)`,
	`INSERT INTO n WITH RECURSIVE c(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM c WHERE i < 29999) SELECT i FROM c`,
	`INSERT INTO instruments (symbol, name, market) SELECT format('I%02d/USD', i), 'x', 'x' FROM n WHERE i < 20`,
	`INSERT INTO candles SELECT ` + pageBar + `, 1, 2, 0.5, 1.5, 10 FROM n`,
	`INSERT INTO signals (instrument, granularity, time, kind, signal, price, verdict, reason) SELECT ` + pageBar + `, 'supertrend-flip',
		'buy', 80.5, 'suppress', 'the trend of the longer timeframe points in the other direction and the volume is low' FROM n WHERE i < 28885`,
	`INSERT INTO snapshots (idem_key, instrument, granularity, event, source, payload, digest)
		SELECT 'paper:' || inst || ':M5:' || at, inst, 'M5', 'flip', 'engine',
			json_object('asOf', at, 'late', json('true'), 'bars', hex(zeroblob(3000))), 'x'
		FROM (SELECT format('I%02d/USD', i % 3) AS inst, strftime('%Y-%m-%dT%H:%M:%S.000Z', '2026-01-05', '+' || (5 * i) || ' minutes') AS at
			FROM n WHERE i < 184)`,
	`INSERT INTO ledger_journal (at, action, reason, context, idempotency_key)
		SELECT '2026-01-05T00:00:00.000000Z', iif(s.id IS NULL, 'skip', 'decision'), 'the bot opens no position on this bar',
			iif(s.id IS NULL, json_object('instrument', 'I00/USD', 'granularity', 'M5'),
				json_object('snapshotId', s.id, 'proposal', json_object('action', 'hold'), 'outcome', 'successful')),
			COALESCE(s.idem_key, 'skip:' || i)
		FROM n LEFT JOIN snapshots s ON i % 16 = 0 AND s.id = i / 16 + 1 WHERE i < 2982 ORDER BY i`,
	`INSERT INTO agents (id, name, instrument, granularity, runtime, allowed_tools) VALUES ('a', 'a', 'I00/USD', 'M5', 'mock', '[]')`,
	`INSERT INTO sessions (id, agent_id) VALUES (1, 'a')`,
	`INSERT INTO runs (agent_id, session_id, snapshot_id, trigger, status, proposal)
		SELECT 'a', 1, i + 1, 'flip', 'succeeded', json_object('action', 'hold', 'reasoning', hex(zeroblob(300))) FROM n WHERE i < 86`,
}

// pageBar is the instrument, the timeframe and the bar time of row i.
const pageBar = `format('I%02d/USD', i % 60 / 3), CASE i % 3 WHEN 0 THEN 'M5' WHEN 1 THEN 'M15' ELSE 'H1' END,
	strftime('%Y-%m-%dT%H:%M:%S.000000Z', '2026-01-05', '+' || (i / 60 * 5) || ' minutes')`

// lastQuery keeps the last query that a read sends.
type lastQuery struct {
	*sql.DB
	query string
}

func (l *lastQuery) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	l.query = query
	return l.DB.QueryContext(ctx, query, args...)
}

// Each read starts with an empty cache, so its pages are what a busy disk must deliver.
func TestReadsTouchFewPages(t *testing.T) {
	ctx := t.Context()
	seeded := testutil.DB(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := seeded.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, q := range pageRows {
		exec(q)
	}
	path := filepath.Join(t.TempDir(), "pages.db")
	exec(`VACUUM INTO ?`, path) // one file without a write-ahead log
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pages atomic.Int64
	name, files, err := vfs.New(pageFS{fstest.MapFS{"pages.db": {Data: data}}, &pages})
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()

	for _, c := range []struct {
		name  string
		limit int64
		rows  int
		read  func(*Server) (int, error)
	}{
		{"status", 200, 184, func(s *Server) (int, error) {
			out, err := s.systemState(ctx)
			if err != nil {
				return 0, err
			}
			return out["stats"].(*queue.Stats).LateEvents24h, nil
		}},
		{"desk", 400, 60, func(s *Server) (n int, err error) {
			rows, err := s.st.DB.QueryContext(ctx, deskQuery)
			if err != nil {
				return 0, err
			}
			defer rows.Close()
			for rows.Next() {
				n++
			}
			return n, rows.Err()
		}},
		{"chart", 300, 62, func(s *Server) (int, error) {
			out := map[string]any{}
			if err := s.chartBot(ctx, nil, "I00/USD", "M5", out); err != nil {
				return 0, err
			}
			return len(out["botDecisions"].(map[string]any)), nil
		}},
		{"keeper", 200, 60, func(s *Server) (int, error) {
			pairs, err := marketdata.PGStore{DB: s.st.DB}.Pairs(ctx)
			return len(pairs), err
		}},
	} {
		// the file system opens no temporary file, so sorts stay in memory
		d, err := sql.Open("sqlite", "file:pages.db?vfs="+name+"&_pragma=temp_store(2)")
		if err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer // the status logs some failed reads and goes on
		pages.Store(0)
		rows, err := c.read(New(Config{Cycles: true}, queue.NewDB(d), slog.New(slog.NewTextHandler(&log, nil))))
		n := pages.Load()
		d.Close()
		t.Logf("%s: %d pages, limit %d", c.name, n, c.limit)
		if err != nil || rows != c.rows || log.Len() > 0 {
			t.Errorf("%s: %d rows, want %d, error %v, log %q", c.name, rows, c.rows, err, log.String())
		}
		if n >= c.limit {
			t.Errorf("%s: %d pages, want fewer than %d", c.name, n, c.limit)
		}
	}

	// the limits also hold without this index, so the plan names it
	last := &lastQuery{DB: seeded}
	if _, err := ledger.Pauses(ctx, last); err != nil {
		t.Fatal(err)
	}
	plan, err := seeded.QueryContext(ctx, "EXPLAIN QUERY PLAN "+last.query)
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	var steps []string
	for plan.Next() {
		var id, parent, unused int
		var step string
		if err := plan.Scan(&id, &parent, &unused, &step); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, step)
	}
	if err := plan.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(steps, "\n"), "SEARCH p USING INDEX ledger_journal_action_idx") {
		t.Errorf("the pauses do not use ledger_journal_action_idx: %q", steps)
	}
}
