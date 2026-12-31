package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

// Test hook for the rule routes.
var ruleNow = time.Now

var errNoAlerts = errors.New("Alerts for this instrument are not available yet, because the program does not store its bars. Choose another instrument.")

// parseRule reads a new or changed rule of a route or a card. It refuses a market without stored bars, where the rule
// would never fire.
func parseRule(raw []byte) (domain.Rule, error) {
	rule, err := domain.ParseRule(raw)
	if err == nil && settings.NoSignals(rule.Instrument) {
		err = errNoAlerts
	}
	return rule, err
}

func (s *Server) rules() rules.Store { return rules.Store{DB: s.st.DB, Now: ruleNow} }

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	list, err := s.rules().List(r.Context())
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rules": list})
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	rule, ok := decodeRule(w, r)
	if !ok {
		return
	}
	id, err := s.rules().Create(r.Context(), rule)
	s.ruleResult(w, id, err)
}

func (s *Server) replaceRule(w http.ResponseWriter, r *http.Request) {
	id, ok := ruleID(w, r)
	if !ok {
		return
	}
	if rule, ok := decodeRule(w, r); ok {
		s.ruleResult(w, id, s.rules().Replace(r.Context(), id, rule))
	}
}

func (s *Server) muteRule(w http.ResponseWriter, r *http.Request) {
	id, ok := ruleID(w, r)
	if !ok {
		return
	}
	var b struct {
		Muted *bool `json:"muted"`
	}
	if !decodeStrict(w, r, &b) {
		return
	}
	if b.Muted == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "muted: required"})
		return
	}
	s.ruleResult(w, id, s.rules().SetMuted(r.Context(), id, *b.Muted))
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	if id, ok := ruleID(w, r); ok {
		s.ruleResult(w, id, s.rules().Delete(r.Context(), id))
	}
}

func ruleID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad rule id"})
	}
	return id, ok
}

func (s *Server) ruleResult(w http.ResponseWriter, id int64, err error) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
	case errors.Is(err, rules.ErrInvalid):
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	case errors.Is(err, rules.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
	case errors.Is(err, rules.ErrLimit):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error()})
	default:
		s.fail500(w, err)
	}
}

// decodeRule reads a rule body. The store validates the rule.
func decodeRule(w http.ResponseWriter, r *http.Request) (domain.Rule, bool) {
	var body json.RawMessage
	if !decodeStrict(w, r, &body) {
		return domain.Rule{}, false
	}
	rule, err := parseRule(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
	return rule, err == nil
}

// decodeStrict reads one JSON value and refuses an unknown field, which decode ignores.
func decodeStrict(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil && dec.Decode(new(any)) != io.EOF {
		err = errors.New("unexpected data after the object")
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body: " + err.Error()})
	}
	return err == nil
}
