package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/strategy"
)

// The engine runs the paper bot only for watched pairs, so dropping a pair stops the
// bot's stop and target fills on its open positions. The console may add pairs freely.
// While Node owns the bot, it may remove one only when the bot is off and holds nothing on that instrument.
// While Go owns the bot, goRemovalRefusal checks each removed pair.

func (s *Server) engineGetJSON(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.cfg.EngineURL, "/")+path, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New("engine answered " + res.Status)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// goRemovalRefusal is the guard while Go owns the bot: the Go store holds the bots and the positions, and the Node
// book is empty. A failed read refuses. The position comes first, because switching the bot off does not free its pair.
func (s *Server) goRemovalRefusal(ctx context.Context, values map[string]any, removed []string) string {
	where := " in the Paper bots card in Settings"
	// A bot that runs from the old flat format has no row in that card.
	if bot, _ := values["bot"].(map[string]any); bot["enabled"] == true && bot["bots"] == nil {
		where = " in the Go settings with PATCH /api/v1/settings"
	}
	const unread = "The alert list was not changed: the open positions of the paper bot could not be read."
	held, err := settings.HeldPairs(ctx, s.st.DB, removed)
	if err != nil {
		return unread
	}
	if len(held) > 0 {
		// An instrument with an empty timeframe matches only a position without a timeframe.
		var bare []string
		for i, p := range held {
			inst, gran, _ := strings.Cut(p, "|")
			held[i], bare = inst+" "+gran, append(bare, inst+"|")
		}
		noTimeframe, err := settings.HeldPairs(ctx, s.st.DB, bare)
		if err != nil {
			return unread
		}
		msg := "Signal alerts stay on for " + strings.Join(held, ", ") + " while the paper bot holds an open position there, because its stop and target are checked only while the pair is watched. The pair stays watched until the position closes. You can switch the bot off before that" + where + ". Remove the pair after the position closes."
		if len(noTimeframe) > 0 {
			msg += " A position there has no timeframe, so the bot does not settle it: only a balance reset closes it, together with every other open position, and a reset has no undo."
		}
		return msg
	}
	for _, p := range removed {
		inst, gran, _ := strings.Cut(p, "|")
		pair := inst + " " + gran
		// The same lookup as the bot hook, so the legacy flat bot counts too.
		bot, err := strategy.ResolveBotFor(ctx, values, inst, gran, strategy.Store{Q: s.st.DB})
		if err != nil {
			return "The alert list was not changed: the paper bot of " + pair + " could not be read."
		}
		if bot.Enabled {
			return "Signal alerts stay on for " + pair + " while its paper bot is on, because the bot trades only watched pairs. First switch the bot off" + where + " and remove the pair."
		}
	}
	return ""
}

// watcherRemovalRefusal returns a message when the posted watcher list would drop a
// pair the paper bot depends on, or when the bot state cannot be read. "" means allowed.
func (s *Server) watcherRemovalRefusal(ctx context.Context, posted json.RawMessage) string {
	var next string
	if json.Unmarshal(posted, &next) != nil {
		return "the watcher list must be a text value"
	}
	var cur struct {
		Watchers    string `json:"watchers"`
		Instrument  any    `json:"instrument"`
		Granularity any    `json:"granularity"`
		Bot         struct {
			Enabled bool `json:"enabled"`
			Bots    map[string]struct {
				Enabled bool `json:"enabled"`
			} `json:"bots"`
		} `json:"bot"`
	}
	if err := s.engineGetJSON(ctx, "/api/settings", &cur); err != nil {
		return "The alert list was not changed: the engine settings could not be read."
	}
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		return "The alert list was not changed: the owner of the paper bot could not be read."
	}
	if snap.Values[settings.JobOwnerKey("bot")] == "go" {
		watch := func(list string) map[string]any {
			return map[string]any{"watchers": list, "instrument": cur.Instrument, "granularity": cur.Granularity}
		}
		return s.goRemovalRefusal(ctx, snap.Values, settings.RemovedPairs(watch(cur.Watchers), watch(next)))
	}
	posts := settings.PairSet(next)
	var removed []string
	for p := range settings.PairSet(cur.Watchers) {
		if !posts[p] {
			removed = append(removed, p)
		}
	}
	if len(removed) == 0 {
		return ""
	}
	botOn := cur.Bot.Enabled
	for _, b := range cur.Bot.Bots {
		botOn = botOn || b.Enabled
	}
	if botOn {
		return "Signal alerts stay on while the paper bot is on, because the bot trades only watched pairs. Turn the bot off in the engine's own settings page first."
	}
	var pf struct {
		Portfolio struct {
			Positions []struct {
				Instrument string `json:"instrument"`
			} `json:"positions"`
		} `json:"portfolio"`
	}
	if err := s.engineGetJSON(ctx, "/api/portfolio", &pf); err != nil {
		return "The alert list was not changed: the paper bot's open positions could not be read."
	}
	for _, r := range removed {
		inst, _, _ := strings.Cut(r, "|")
		for _, p := range pf.Portfolio.Positions {
			// A case-folded match errs towards refusing, which is the safe side.
			if strings.EqualFold(strings.TrimSpace(p.Instrument), inst) {
				return "Signal alerts stay on for " + inst + " while the paper bot holds an open position there, because the bot needs the pair watched to close it."
			}
		}
	}
	return ""
}
