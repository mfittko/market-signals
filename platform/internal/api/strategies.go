package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/evaluation"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// Strategies are versioned prompts. An agent judges entries with the active
// version of the strategy it points at. Saving an edit adds a version and makes
// it active; older versions stay readable, so a change is always reversible.
// These rows live in the console database only. The live engine keeps its own.

const maxPrompt = chat.MaxStrategyText

// maxPromptBody caps a request that carries one prompt. JSON escaping grows a byte to
// at most six (\u00XX), so a prompt at maxPrompt always fits and the decoded length
// check answers instead of the body reader.
const maxPromptBody = 6*maxPrompt + 16<<10

var errArchived = errors.New("strategy is archived")

var errNameTaken = errors.New("strategy name differs only in case")

// Every strategy write names the highest version the caller loaded (baseVersion).
// The check runs in the write's transaction inside db.Write, which makes the api's writes
// serial, so a write based on a stale view stores nothing. platform/docs/write-preconditions.md owns the convention.
var errBaseRequired = errors.New("baseVersion is required")

type staleBase struct{ current int }

func (e staleBase) Error() string { return "stale base version" }

// checkBase reads the current highest version of name and compares it with base.
// A nil base passes only while the name has no rows. Call it inside db.Write.
func checkBase(ctx context.Context, tx *sql.Tx, name string, base *int) (int, error) {
	var cur int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(max(version),0) FROM strategies WHERE name=$1`, name).Scan(&cur); err != nil {
		return 0, err
	}
	if base == nil {
		if cur > 0 {
			return cur, errBaseRequired
		}
		return cur, nil
	}
	if *base != cur {
		return cur, staleBase{cur}
	}
	return cur, nil
}

// decodeOrEmpty is decode for a body whose fields are all optional to the decoder: an
// empty body reads as {}, so a bodiless activate or archive reaches the missing-base check.
func decodeOrEmpty(w http.ResponseWriter, r *http.Request, v any, max int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body: " + err.Error()})
		return false
	}
	return true
}

// writePrecondition answers a failed base check and reports whether it did.
func writePrecondition(w http.ResponseWriter, err error) bool {
	var stale staleBase
	switch {
	case errors.Is(err, errBaseRequired):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "baseVersion is required for an existing strategy",
			"hint": "send the highest version you loaded", "code": "base_version_required"})
	case errors.As(err, &stale):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "another tab or client changed this strategy",
			"hint": "reload to see the current version", "code": "stale_base_version", "currentVersion": stale.current})
	default:
		return false
	}
	return true
}

type strategySummary struct {
	Name          string    `json:"name"`
	ActiveVersion *int      `json:"activeVersion"`
	Versions      int       `json:"versions"`
	Agents        int       `json:"agents"`
	Bots          int       `json:"bots"` // pairs whose enabled Go bot uses the strategy
	Archived      bool      `json:"archived"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// reader is the database or a transaction.
type reader interface {
	strategy.Querier
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// botPairs returns the pairs whose enabled Go bot uses each strategy, by strategy name.
func botPairs(ctx context.Context, q reader) (map[string][]string, error) {
	snap, err := settings.Load(ctx, q)
	if err != nil {
		return nil, err
	}
	_, pairs, err := evaluation.TradedStrategies(ctx, q, snap.Values)
	return pairs, err
}

func (s *Server) listStrategies(w http.ResponseWriter, r *http.Request) {
	list, err := strategyList(r.Context(), s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"strategies": list})
}

func strategyList(ctx context.Context, q reader) ([]strategySummary, error) {
	bots, err := botPairs(ctx, q)
	if err != nil {
		return nil, err
	}
	// the newest created_at comes from the joined row, a plain column, so SQLite reads it as a time;
	// a strategy is archived when every version is
	rows, err := q.QueryContext(ctx, `
		SELECT g.name, g.active_version, g.n,
		  (SELECT count(*) FROM agents a WHERE a.strategy_name = g.name),
		  l.created_at, g.archived
		FROM (SELECT name,
		    max(version) FILTER (WHERE active AND NOT archived) AS active_version,
		    count(*) AS n,
		    count(*) FILTER (WHERE NOT archived) = 0 AS archived
		  FROM strategies GROUP BY name) g
		JOIN strategies l ON l.name = g.name
		  AND l.version = (SELECT version FROM strategies v WHERE v.name = g.name ORDER BY created_at DESC, version DESC LIMIT 1)
		ORDER BY g.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []strategySummary{}
	for rows.Next() {
		var x strategySummary
		if err := rows.Scan(&x.Name, &x.ActiveVersion, &x.Versions, &x.Agents, &x.UpdatedAt, &x.Archived); err != nil {
			return nil, err
		}
		x.Bots = len(bots[x.Name])
		out = append(out, x)
	}
	return out, rows.Err()
}

type strategyVersion struct {
	Version   int       `json:"version"`
	Prompt    string    `json:"prompt"`
	Kind      string    `json:"kind"` // spec or prompt-only
	Active    bool      `json:"active"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

func (s *Server) getStrategy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// A spec is a JSON object. NULL and any other JSON value count as no spec.
	rows, err := s.st.DB.QueryContext(r.Context(),
		`SELECT version, prompt, CASE WHEN json_type(spec)='object' THEN 'spec' ELSE 'prompt-only' END,
		active AND NOT archived, created_by, created_at FROM strategies WHERE name=$1 ORDER BY version DESC`, name)
	if err != nil {
		s.fail500(w, err)
		return
	}
	defer rows.Close()
	out := []strategyVersion{}
	for rows.Next() {
		var v strategyVersion
		if err := rows.Scan(&v.Version, &v.Prompt, &v.Kind, &v.Active, &v.CreatedBy, &v.CreatedAt); err != nil {
			s.fail500(w, err)
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		s.fail500(w, err)
		return
	}
	if len(out) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such strategy"})
		return
	}
	scopes := []map[string]string{}
	if sr, err := s.st.DB.QueryContext(r.Context(), `SELECT DISTINCT instrument, granularity FROM (
			SELECT instrument, granularity FROM agents WHERE strategy_name=$1
			UNION SELECT instrument, granularity FROM strategies WHERE name=$1 AND instrument IS NOT NULL AND granularity IS NOT NULL) x ORDER BY 1,2`, name); err == nil {
		defer sr.Close()
		for sr.Next() {
			var in, gr string
			if sr.Scan(&in, &gr) == nil {
				scopes = append(scopes, map[string]string{"instrument": in, "granularity": gr})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "versions": out, "scopes": scopes})
}

// saveVersion adds a version and makes it the only active one. Posting to a new
// name creates the strategy at version 1. Inherit from the active version
// the console edits, falling back to the latest when none is active.
func (s *Server) saveVersion(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var b struct {
		Prompt        string          `json:"prompt"`
		Instrument    string          `json:"instrument"`  // scope for a brand new strategy
		Granularity   string          `json:"granularity"` // ignored when an earlier version exists
		BaseVersion   *int            `json:"baseVersion"` // omitted only to create a new strategy
		EditedVersion *int            `json:"editedVersion"`
		Spec          json.RawMessage `json:"spec"` // optional; when absent the edited version's spec carries over
	}
	if !decode(w, r, &b, maxPromptBody) {
		return
	}
	b.Prompt = strings.TrimSpace(b.Prompt)
	if b.Instrument != "" || b.Granularity != "" {
		if err := checkScope(b.Instrument, b.Granularity); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	var spec any // nil keeps the previous spec
	if len(b.Spec) > 0 && string(b.Spec) != "null" {
		// store the validated value, never the raw request bytes
		norm, err := strategy.NormalizeSpec(b.Spec)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		spec = string(norm)
	}
	switch {
	case !settings.StrategyName.MatchString(name): // the write below also checks the case
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "name: letters, digits, space, dot, dash or underscore, up to 64, no leading or trailing space"})
		return
	case b.Prompt == "":
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "prompt is empty"})
		return
	case len(b.Prompt) > maxPrompt:
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "prompt is over 32 KB"})
		return
	}
	var version int
	// db.Write makes the api's writes serial, so versions stay unique, one is active and two names
	// that differ only in case are never both created
	err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error {
		// archived means every version is archived, the same rule as the list and setArchived;
		// an imported name with one archived old version stays editable
		var exact, folded, live int
		var active sql.NullInt64
		if err := tx.QueryRowContext(r.Context(), `SELECT count(*) FILTER (WHERE name=$1), count(*), count(*) FILTER (WHERE name=$1 AND NOT archived),
			max(version) FILTER (WHERE name=$1 AND active AND NOT archived)
			FROM strategies WHERE lower(name)=lower($1)`, name).Scan(&exact, &folded, &live, &active); err != nil {
			return err
		}
		if exact == 0 && folded > 0 {
			return errNameTaken
		}
		if exact > 0 && live == 0 {
			return errArchived
		}
		latest, err := checkBase(r.Context(), tx, name, b.BaseVersion)
		if err != nil {
			return err
		}
		// Activation can change the prompt's predecessor without advancing latest.
		edited := latest
		if active.Valid {
			edited = int(active.Int64)
		}
		if b.EditedVersion != nil && *b.EditedVersion != edited {
			return staleBase{latest}
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE strategies SET active=false WHERE name=$1`, name); err != nil {
			return err
		}
		return tx.QueryRowContext(r.Context(), `
			INSERT INTO strategies (name,version,prompt,spec,instruments,created_by,created_at,active,archived,instrument,granularity,dedicated)
			SELECT $1, $7+1, $2,
			  COALESCE($5, p.spec), p.instruments, 'console', $6, true, false,
			  CASE WHEN p.version IS NULL THEN NULLIF($3,'') ELSE p.instrument END,
			  CASE WHEN p.version IS NULL THEN NULLIF($4,'') ELSE p.granularity END,
			  COALESCE(p.dedicated, $3 <> '')
			FROM (SELECT 1) one
			LEFT JOIN strategies p ON p.name=$1 AND p.version=$8
			RETURNING version`, name, b.Prompt, b.Instrument, b.Granularity, spec, db.TS(time.Now()), latest, edited).Scan(&version)
	})
	if errors.Is(err, errArchived) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "this strategy is archived; restore it before editing"})
		return
	}
	if errors.Is(err, errNameTaken) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "a strategy with this name in different case exists; use that name"})
		return
	}
	if writePrecondition(w, err) {
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name, "version": version})
}

var errNoVersion = errors.New("no such version")

// activateTx makes a version that is not archived the active one and returns the highest version. It refuses with
// errNoVersion or with an error of checkBase. The route and the card of the copilot share it.
func activateTx(ctx context.Context, tx *sql.Tx, name string, version int, base *int) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM strategies WHERE name=$1 AND version=$2 AND NOT archived`, name, version).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, errNoVersion
	}
	cur, err := checkBase(ctx, tx, name, base)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE strategies SET active=false WHERE name=$1`, name); err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE strategies SET active=true WHERE name=$1 AND version=$2`, name, version)
	return cur, err
}

// activateVersion makes an existing version the active one again (rollback).
func (s *Server) activateVersion(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ver, convErr := strconv.Atoi(r.PathValue("version"))
	if convErr != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such version"})
		return
	}
	var b struct {
		BaseVersion *int `json:"baseVersion"`
	}
	if !decodeOrEmpty(w, r, &b, 1<<10) {
		return
	}
	if b.BaseVersion == nil {
		writePrecondition(w, errBaseRequired)
		return
	}
	var cur int
	err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) (err error) {
		cur, err = activateTx(r.Context(), tx, name, ver, b.BaseVersion)
		return err
	})
	if writePrecondition(w, err) {
		return
	}
	if errors.Is(err, errNoVersion) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": cur})
}

// archived retires a strategy: every version is archived, so no snapshot uses it and
// the console hides it by default. The console refuses it while an agent or an enabled Go bot
// still uses it. Restore clears archived on every version, including a version that was archived before the strategy was.
func (s *Server) setArchived(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var b struct {
		Archived    *bool `json:"archived"`
		BaseVersion *int  `json:"baseVersion"`
	}
	if !decodeOrEmpty(w, r, &b, 1<<10) {
		return
	}
	if b.BaseVersion == nil {
		writePrecondition(w, errBaseRequired)
		return
	}
	if b.Archived == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "archived is required"})
		return
	}
	var agents, rows, cur int
	var pairs []string
	err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(r.Context(), `SELECT count(*) FROM strategies WHERE name=$1`, name).Scan(&rows); err != nil || rows == 0 {
			return err
		}
		var err error
		if cur, err = checkBase(r.Context(), tx, name, b.BaseVersion); err != nil {
			return err
		}
		if *b.Archived {
			if err := tx.QueryRowContext(r.Context(), `SELECT count(*) FROM agents WHERE strategy_name=$1`, name).Scan(&agents); err != nil || agents > 0 {
				return err
			}
			bots, err := botPairs(r.Context(), tx)
			if pairs = bots[name]; err != nil || len(pairs) > 0 {
				return err
			}
		}
		_, err = tx.ExecContext(r.Context(), `UPDATE strategies SET archived=$2 WHERE name=$1`, name, *b.Archived)
		return err
	})
	switch {
	case writePrecondition(w, err):
	case err != nil:
		s.fail500(w, err)
	case rows == 0:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such strategy"})
	case agents > 0:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "agents still use this strategy; assign them another one first", "agents": agents})
	case len(pairs) > 0:
		writeJSON(w, http.StatusConflict, map[string]any{"error": "paper bots still use this strategy: " + strings.ReplaceAll(strings.Join(pairs, ", "), "|", " ") +
			"; switch each bot off in the Paper bots card on the page Bots or with PATCH /api/v1/settings, or give it another strategy with PATCH /api/v1/settings", "bots": len(pairs)})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": cur})
	}
}
