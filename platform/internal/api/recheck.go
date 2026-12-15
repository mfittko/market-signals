package api

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/prompt"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

var (
	errRecheckNotOwner = errors.New("jobOwner.alerts is not go")
	notOwnerBody       = map[string]any{"ok": false, "error": "the engine owns rechecks until jobOwner.alerts is go"}
)

// recheck asks the recheck gate about the newest flip of a view, or the flip at ?signal=<time>, and stores the
// answer as a new rechecks row. It never writes the signals or signal_snapshots rows it reads. It runs only while
// jobOwner.alerts is go, so the engine stays the one writer of recheck history while it owns alerts.
func (s *Server) recheck(w http.ResponseWriter, r *http.Request) {
	var b struct{ Instrument, Granularity, TZ string }
	if !decode(w, r, &b, 4<<10) {
		return
	}
	zone, zoneErr := time.LoadLocation(b.TZ)
	// Local names the server zone, and the zone name reaches the model payload.
	if checkScope(b.Instrument, b.Granularity) != nil || b.TZ == "" || b.TZ == "Local" || zoneErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "instrument, granularity and tz are required"})
		return
	}
	ctx, d := r.Context(), s.st.DB
	snap, err := settings.Load(ctx, d)
	if err != nil {
		s.fail500(w, err)
		return
	}
	if snap.Values[settings.JobOwnerKey("alerts")] != "go" {
		writeJSON(w, http.StatusConflict, notOwnerBody)
		return
	}
	flip := alert.Signal{Instrument: b.Instrument, Granularity: b.Granularity}
	param := r.URL.Query().Get("signal")
	q := `SELECT time, signal, price FROM signals WHERE instrument = $1 AND granularity = $2 AND kind = 'supertrend-flip'`
	if param == "" {
		err = d.QueryRowContext(ctx, q+` ORDER BY time DESC LIMIT 1`, b.Instrument, b.Granularity).Scan(&flip.Time, &flip.Signal, &flip.Price)
	} else if at, perr := legacy.ParseTime(param); perr != nil {
		err = sql.ErrNoRows // no stored row has a time that does not parse
	} else {
		err = d.QueryRowContext(ctx, q+` AND time = $3`, b.Instrument, b.Granularity, db.TS(at)).Scan(&flip.Time, &flip.Signal, &flip.Price)
		if errors.Is(err, sql.ErrNoRows) {
			var other bool
			if err := d.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM signals WHERE instrument = $1 AND granularity = $2 AND time = $3)`,
				b.Instrument, b.Granularity, db.TS(at)).Scan(&other); err != nil {
				s.fail500(w, err)
				return
			}
			if other { // a recheck judges a trend thesis, which an impulse never asserted
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "impulse signals are not recheckable"})
				return
			}
		}
	}
	switch {
	case errors.Is(err, sql.ErrNoRows) && param != "":
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "unknown signal '" + param + "' for this view"})
		return
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "no signal recorded for this view yet"})
		return
	case err != nil:
		s.fail500(w, err)
		return
	}

	in, err := s.recheckInput(r, flip, zone, snap.Values)
	if err != nil {
		s.fail500(w, err)
		return
	}
	if s.cfg.RecheckProviders != nil {
		if in.Providers, err = s.cfg.RecheckProviders(ctx); err != nil {
			s.fail500(w, err)
			return
		}
	}
	v, err := runtime.Recheck(ctx, in)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	err = db.Write(ctx, d, func(tx *sql.Tx) error {
		// Ownership can change during the model call. Check again under the write lock.
		snap, err := settings.Load(ctx, tx)
		if err != nil {
			return err
		}
		if snap.Values[settings.JobOwnerKey("alerts")] != "go" {
			return errRecheckNotOwner
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO rechecks (source_key, instrument, granularity, signal_time, at, verdict, reason, prompt_version)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, "go:recheck:"+rand.Text(), b.Instrument, b.Granularity, db.TS(flip.Time), db.TS(at),
			v.Verdict, v.StoredReason(), v.PromptVersion)
		return err
	})
	if errors.Is(err, errRecheckNotOwner) {
		writeJSON(w, http.StatusConflict, notOwnerBody)
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "verdict": v.Verdict, "reason": v.Reason,
		"at": at.Format("2006-01-02T15:04:05.000Z"), "promptVersion": v.PromptVersion})
}

// recheckInput reads the stored bars since the flip, the axes of its snapshot, the recheck prompt and the providers.
func (s *Server) recheckInput(r *http.Request, flip alert.Signal, zone *time.Location, vals map[string]any) (runtime.RecheckInput, error) {
	ctx, d := r.Context(), s.st.DB
	in := runtime.RecheckInput{Flip: flip, Location: zone, Settings: vals}
	rows, err := d.QueryContext(ctx, `SELECT time, open, high, low, close, volume FROM candles
		WHERE instrument = $1 AND granularity = $2 AND time >= $3 ORDER BY time`, flip.Instrument, flip.Granularity, db.TS(flip.Time))
	if err != nil {
		return in, err
	}
	defer rows.Close()
	for rows.Next() {
		var c runtime.RecheckBar
		if err := rows.Scan(&c.Time, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
			return in, err
		}
		in.Bars = append(in.Bars, c)
	}
	if err := rows.Err(); err != nil {
		return in, err
	}
	var text string
	err = d.QueryRowContext(ctx, `SELECT snapshot FROM signal_snapshots WHERE instrument = $1 AND granularity = $2 AND time = $3`,
		flip.Instrument, flip.Granularity, db.TS(flip.Time)).Scan(&text)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return in, err
	}
	var snapshot struct {
		Axes json.RawMessage `json:"axes"`
	}
	if err == nil && json.Unmarshal([]byte(text), &snapshot) == nil {
		in.Axes = snapshot.Axes // a snapshot that does not parse sends no axes, as in the engine
	}
	gates, err := prompt.List(ctx, d)
	if err != nil {
		return in, err
	}
	in.System, in.PromptVersion = gates["recheck"].Prompt, gates["recheck"].PromptVersion
	return in, nil
}
