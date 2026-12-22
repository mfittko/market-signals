package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/rules"
)

const defaultCooldownBars = 5

// Test hook for the rule routes.
var ruleNow = time.Now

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

// decodeRule reads a rule body and fills the default mode and cooldown. The store validates the rest.
func decodeRule(w http.ResponseWriter, r *http.Request) (domain.Rule, bool) {
	var b struct {
		Version      int             `json:"version"`
		Instrument   string          `json:"instrument"`
		Timeframe    string          `json:"timeframe"`
		Conditions   json.RawMessage `json:"conditions"` // raw, because a repeated key decodes into the elements of the first
		CooldownBars *int            `json:"cooldownBars"`
		ExpiresAt    string          `json:"expiresAt"`
		Mode         string          `json:"mode"`
	}
	if !decodeStrict(w, r, &b) {
		return domain.Rule{}, false
	}
	refuse := func(msg string) (domain.Rule, bool) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": msg})
		return domain.Rule{}, false
	}
	var conditions []struct {
		domain.Condition
		Threshold *float64 `json:"threshold"` // hides Condition.Threshold, so a missing one is not read as 0
	}
	if b.Conditions != nil { // the store refuses missing conditions
		dec := json.NewDecoder(bytes.NewReader(b.Conditions))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&conditions); err != nil {
			return refuse("conditions: " + err.Error())
		}
	}
	rule := domain.Rule{Version: b.Version, Instrument: b.Instrument, Timeframe: b.Timeframe, CooldownBars: defaultCooldownBars, Mode: "once"}
	for i, in := range conditions {
		c := in.Condition
		if in.Threshold != nil {
			c.Threshold = *in.Threshold
		} else if domain.ConditionKind(c.Kind).Threshold {
			return refuse(fmt.Sprintf("conditions[%d].threshold: required for %s", i, c.Kind))
		}
		rule.Conditions = append(rule.Conditions, c)
	}
	if b.CooldownBars != nil {
		rule.CooldownBars = *b.CooldownBars
	}
	if b.Mode != "" {
		rule.Mode = b.Mode
	}
	if b.ExpiresAt != "" { // the store refuses a missing expiry
		at, err := time.Parse(time.RFC3339, b.ExpiresAt)
		if err != nil {
			return refuse("expiresAt: expected an RFC 3339 time")
		}
		rule.ExpiresAt = at
	}
	return rule, true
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
