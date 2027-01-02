// Package api is the control-plane HTTP surface: the operator console API, the
// engine ingest API and the authenticated worker runtime protocol.
package api

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mfittko/market-signals/platform/fixtures"
	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/alpaca"
	"github.com/mfittko/market-signals/platform/internal/chat"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/legacy"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/monitor"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/research"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

// snapshotTooLargeHint covers both refusals: the snapshot alone, or with the agent's strategy prompt in it.
const snapshotTooLargeHint = "the snapshot, alone or with the agent's strategy prompt, is over the size limit; shorten the strategy prompt or the snapshot"

type Config struct {
	WorkerToken string
	IngestToken string
	// OperatorToken guards the operator routes (bot model calls, paper halt and balance resets, the Alpaca key and test order). Empty disables them.
	OperatorToken  string
	STTBin         string            // absolute path to the local transcription wrapper, set only at startup
	ClaudeBin      string            // the claude program found at the start; "" when there is none
	Feeds          *marketdata.Feeds // the price sources of the charts and the live price; nil means none
	AllowedOrigins []string
	// Login is the console login. The zero value asks for none.
	Login Login
	// BackupDir is the root of the daily backups; health reports the newest one. Empty when unset.
	BackupDir string
	// SpreadsFile is the spreads file of queue.ResolvePaperTerms, which the paper preview reads.
	SpreadsFile string
	// Native chat requires both a model and a template of tool providers.
	ChatModel func(context.Context) (runtime.Chatter, error)
	ChatTools *chat.ToolGateway
	// VoiceTransport connects to the voice provider; nil means the default transport, tests connect a double.
	VoiceTransport http.RoundTripper
	// Complete answers one plain chat turn for strategy coaching and news triage. The api always sets it; an
	// unconfigured model returns a not_configured runtime.ModelError, which the callers treat like nil.
	Complete func(ctx context.Context, messages []map[string]any) (string, error)
	// ModelConfigured reads the gateway's per-call config and reports whether Complete has a model. News
	// triage asks it before it marks a headline pending. A non-nil error means the config read failed, which
	// says nothing about the model. Nil means Complete is assumed to have one.
	ModelConfigured func(ctx context.Context) (bool, error)
	// RecheckProviders returns the recheck gate's primary and optional fallback model. Nil or an empty list answers
	// the recheck route with the engine's no-provider error.
	RecheckProviders func(ctx context.Context) ([]runtime.FilterProvider, error)
	// MonitorLastPass is the monitor loop's last clean pass, which health reports. Nil when no monitor runs.
	MonitorLastPass *monitor.LastPass
	// FeedHealth is the candle keeper's newest sweep, which health reports. Nil when no keeper runs.
	FeedHealth *marketdata.FeedHealth
	// BotSkips holds the last skipped bar of each bot, which the bot hooks store and health reports. Nil when no bot runs.
	BotSkips *sync.Map
	// Cycles is true when this process runs the cycle runner; only then does health report cycle conditions.
	Cycles bool
	// SchemaNewer is true when a newer version of the program migrated the database; health then reports it.
	SchemaNewer bool
	// Swing holds the open trades of the index pullback forward test. The swing route answers no trade while it
	// is nil or empty, which is the case while the recorder is off.
	Swing *research.OpenTrades
}

type Server struct {
	cfg  Config
	st   *queue.Store
	gw   *tools.Gateway
	log  *slog.Logger
	mux  *http.ServeMux
	boot time.Time
	bld  map[string]any
	hub  *sigHub
	tri  *newsTriage
	// prices answers the price route; one source per server, so every viewer shares its cache.
	prices       *marketdata.PriceSource
	sttTransport http.RoundTripper
	// alpacaNetwork replaces the network behind the address guard of the Alpaca client in tests; nil is the real one.
	alpacaNetwork http.RoundTripper
	alpacaLatest  alpaca.Latest // what RunAlpaca saw last
	alpacaNames   alpaca.Names
	// tails holds the live route's forming bars; one cache per server, shared by every viewer.
	tails tailCache
	// windows holds the live route's whole windows of pairs without fresh stored bars, for the market pages and the tiles,
	// and the M1 windows for the unfinished bars of a new source.
	windows tailCache
	// streamsDone closes once at shutdown and ends every open event stream and the voice session; other requests keep their context.
	streamsDone chan struct{}
	stopOnce    sync.Once
	voice       *voiceRoute
	proposals   sync.Map // confirmation key -> pendingProposal
	proposalNow func() time.Time
	sessionNow  func() time.Time
	// setup is the open setup of a new authenticator, and setupHash the hash of the recovery code that opened it. Only
	// checkCode uses both, inside db.Write. A restart forgets them, and the row then still holds the old state.
	setup     factorSetup
	setupHash string
	pingEvery time.Duration // of an open event stream, which then also checks its session
}

func New(cfg Config, st *queue.Store, log *slog.Logger) *Server {
	if cfg.Feeds == nil {
		cfg.Feeds = marketdata.NewFeeds(nil)
	}
	s := &Server{cfg: cfg, st: st, gw: &tools.Gateway{Store: st}, log: log, mux: http.NewServeMux(), boot: time.Now(), hub: newSigHub(), tri: newNewsTriage(), streamsDone: make(chan struct{})}
	s.prices = &marketdata.PriceSource{Feeds: cfg.Feeds}
	s.proposalNow, s.sessionNow, s.pingEvery = time.Now, time.Now, 15*time.Second
	s.tails.feeds, s.tails.count = cfg.Feeds, 3
	s.windows.feeds, s.windows.count = cfg.Feeds, liveWindow+1 // the complete bars and the forming one
	s.windows.places, s.windows.wait = make(chan struct{}, tileReads), tileWait
	s.windows.others = make(chan struct{}, newSourceReads)
	s.gw.Predictions.LoadCandles = s.predictionCandles
	bi, _ := debug.ReadBuildInfo()
	s.bld = buildFields(bi, executableTime())
	s.voice = &voiceRoute{log: log, origins: cfg.AllowedOrigins, stop: s.streamsDone, prepare: s.voiceConfig, detection: s.storedDetection, answer: s.answerQuestion}
	s.routes()
	return s
}

// StopStreams ends every open event stream and the voice session, so a graceful shutdown does not wait on them. Safe to call twice.
func (s *Server) StopStreams() { s.stopOnce.Do(func() { close(s.streamsDone) }) }

// buildFields reports the commit from the Go VCS stamp. A binary built without VCS info (go test) reports "unknown".
func buildFields(bi *debug.BuildInfo, builtAt *time.Time) map[string]any {
	out := map[string]any{"commit": "unknown", "dirty": false, "builtAt": builtAt}
	if bi == nil {
		return out
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			out["commit"] = s.Value
		case "vcs.modified":
			out["dirty"] = s.Value == "true"
		}
	}
	return out
}

// executableTime is read once at start: a deploy replaces the file on disk while this process keeps running.
func executableTime() *time.Time {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return nil
	}
	t := fi.ModTime()
	return &t
}

// contractVersion is the console contract version. Raise it when a response shape changes incompatibly.
const contractVersion = "1"

func (s *Server) Handler() http.Handler {
	h := s.hostGuard(s.originGuard(s.loginGuard(s.mux)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-MS-Contract", contractVersion)
		h.ServeHTTP(w, r)
	})
}

// hostName strips the port from a Host header or an Origin host.
func hostName(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

// servedHost reports whether a Host value is a loopback name or a configured console host.
func (s *Server) servedHost(hostport string) bool {
	h := hostName(strings.TrimSpace(hostport))
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		return true
	}
	for _, a := range s.cfg.AllowedOrigins {
		if h == hostName(a) {
			return true
		}
	}
	return false
}

// hostGuard refuses any request whose Host header is not a loopback name or a configured console
// host. A DNS-rebinding page controls both its Origin and its Host, so matching the two proves
// nothing: the Host itself must be one we serve. This covers reads as well as writes. The console
// proxy rewrites Host to the API address and forwards the page host in X-Forwarded-Host, so every
// forwarded host must pass the same check.
func (s *Server) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := s.servedHost(r.Host)
		for _, v := range r.Header.Values("X-Forwarded-Host") {
			for _, fh := range strings.Split(v, ",") {
				ok = ok && s.servedHost(fh)
			}
		}
		if !ok {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "host not allowed"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RunReaper resolves expired leases, wakes follow-ups and expires stale queue entries until ctx ends.
func (s *Server) RunReaper(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			res, err := s.st.Reap(ctx)
			if err != nil && ctx.Err() == nil {
				s.log.Error("reap failed", "err", err)
			} else if res.Expired+res.Woken+res.Aged > 0 {
				s.log.Info("reaped", "expiredLeases", res.Expired, "woken", res.Woken, "expiredInQueue", res.Aged)
			}
		}
	}
}

func (s *Server) routes() {
	m := s.mux
	// operator console (origin-guarded; every route needs a session while a login is configured, see loginGuard)
	m.HandleFunc("GET /api/v1/session", s.getSession)
	m.HandleFunc("POST /api/v1/session", s.logIn)
	m.HandleFunc("DELETE /api/v1/session", s.logOut)
	m.HandleFunc("GET /api/v1/health", s.health)
	m.HandleFunc("POST /api/v1/transcribe", s.transcribe)
	if s.cfg.ChatModel != nil && s.cfg.ChatTools != nil && s.st != nil && s.st.DB != nil {
		m.HandleFunc("POST /api/v1/chat", s.chatTurn)
		m.HandleFunc("POST /api/v1/chat/suggestions", s.chatSuggestions)
		m.HandleFunc("GET /api/v1/chat/threads", s.chatHistory)
		m.HandleFunc("GET /api/v1/chat/threads/{thread}/messages", s.chatHistory)
		m.HandleFunc("DELETE /api/v1/chat/threads/{thread}", s.chatDelete)
		m.HandleFunc("POST /api/v1/chat/confirm", s.chatConfirm)
		m.HandleFunc("POST /api/v1/chat/undo", s.chatUndo)
		m.Handle("GET /api/v1/voice", s.voice)
	}
	m.HandleFunc("GET /api/v1/agents", s.listAgents)
	m.HandleFunc("GET /api/v1/desk", s.desk)
	m.HandleFunc("GET /api/v1/search", s.searchInstruments)
	m.HandleFunc("GET /api/v1/swing-trades", s.swingTrades)
	m.HandleFunc("GET /api/v1/instruments/{slug}", s.instrument)
	m.HandleFunc("GET /api/v1/instruments/{slug}/live", s.live)
	m.HandleFunc("GET /api/v1/instruments/{slug}/news", s.news)
	m.HandleFunc("GET /api/v1/instruments/{slug}/price", s.price)
	m.HandleFunc("GET /api/v1/portfolio", s.portfolio)
	m.HandleFunc("GET /api/v1/paper-preview", s.paperPreview)
	m.HandleFunc("GET /api/v1/signals", s.signalFeed)
	m.HandleFunc("POST /api/v1/agents", s.upsertAgent)
	m.HandleFunc("PATCH /api/v1/agents/{id}", s.patchAgent)
	m.HandleFunc("GET /api/v1/memories", s.listMemories)
	m.HandleFunc("POST /api/v1/memories", s.writeMemory)
	m.HandleFunc("GET /api/v1/gate-prompts", s.gatePrompts)
	m.HandleFunc("POST /api/v1/gate-prompts", s.writePrompt)
	m.HandleFunc("POST /api/v1/predict", s.predict)
	m.HandleFunc("GET /api/v1/predictions", s.predictions)
	m.HandleFunc("GET /api/v1/evaluation", s.evaluation)
	m.HandleFunc("GET /api/v1/evaluation/shadow", s.shadowComparison)
	m.HandleFunc("GET /api/v1/strategy-reviews", s.strategyReviews)
	m.HandleFunc("GET /api/v1/watches", s.watches)
	m.HandleFunc("GET /api/v1/watches/{id}/audit", s.watchAudit)
	m.HandleFunc("GET /api/v1/strategies", s.listStrategies)
	m.HandleFunc("POST /api/v1/strategies/grill", s.grill)
	m.HandleFunc("POST /api/v1/strategies/autogrill", s.autoGrill)
	m.HandleFunc("GET /api/v1/strategies/{name}", s.getStrategy)
	m.HandleFunc("POST /api/v1/strategies/{name}/versions", s.saveVersion)
	m.HandleFunc("POST /api/v1/strategies/{name}/archive", s.setArchived)
	m.HandleFunc("POST /api/v1/strategies/{name}/versions/{version}/activate", s.activateVersion)
	m.HandleFunc("GET /api/v1/positions", s.listPositions)
	m.HandleFunc("GET /api/v1/positions/{id}", s.getPosition)
	m.HandleFunc("GET /api/v1/decision-coverage", s.decisionCoverage)
	m.HandleFunc("GET /api/v1/runs", s.listRuns)
	m.HandleFunc("GET /api/v1/runs/{id}", s.getRun)
	m.HandleFunc("GET /api/v1/runs/{id}/chart", s.runChart)
	m.HandleFunc("POST /api/v1/runs", s.triggerRun)
	m.HandleFunc("POST /api/v1/runs/{id}/cancel", s.cancelRun)
	m.HandleFunc("GET /api/v1/settings", s.getSettings)
	m.HandleFunc("PATCH /api/v1/settings", s.patchSettings)
	m.HandleFunc("GET /api/v1/model-price", s.modelPrice)
	m.HandleFunc("GET /api/v1/alert-deliveries", s.alertDeliveries)
	m.HandleFunc("GET /api/v1/alpaca", s.getAlpaca)
	m.HandleFunc("GET /api/v1/sources", s.getSources)
	m.HandleFunc("GET /api/v1/sources/oanda", s.getOandaSource)
	m.HandleFunc("GET /api/v1/sources/alpaca/names", s.searchSourceNames)
	m.HandleFunc("POST /api/v1/sources/{id}/first-instruments", s.addFirstInstruments)
	m.HandleFunc("POST /api/v1/sources/{id}/instruments", s.addSourceInstrument)
	m.HandleFunc("DELETE /api/v1/sources/{id}/instruments/{ticker}", s.removeSourceInstrument)
	m.HandleFunc("POST /api/v1/recheck", s.recheck)
	m.HandleFunc("POST /api/v1/bot-pauses/{id}/resume", s.resumeBot)
	// operator routes (bearer MS_OPERATOR_TOKEN)
	m.Handle("PUT /api/v1/operator/bot-model-calls", s.bearer(s.cfg.OperatorToken, s.putBotModelCalls))
	m.Handle("PUT /api/v1/operator/alpaca/key", s.bearer(s.cfg.OperatorToken, s.putAlpacaKey))
	m.Handle("DELETE /api/v1/operator/alpaca/key", s.bearer(s.cfg.OperatorToken, s.deleteAlpacaKey))
	m.Handle("POST /api/v1/operator/alpaca/test-order", s.bearer(s.cfg.OperatorToken, s.postAlpacaTestOrder))
	m.Handle("POST /api/v1/operator/paper/reset-halt", s.bearer(s.cfg.OperatorToken, s.resetHalt))
	m.Handle("POST /api/v1/operator/paper/reset-balance", s.bearer(s.cfg.OperatorToken, s.resetBalance))
	m.HandleFunc("GET /api/v1/stream", s.stream)
	// alert rules (origin-guarded, no token)
	m.HandleFunc("GET /api/v1/alert-rules", s.listRules)
	m.HandleFunc("POST /api/v1/alert-rules", s.createRule)
	m.HandleFunc("PUT /api/v1/alert-rules/{id}", s.replaceRule)
	m.HandleFunc("PATCH /api/v1/alert-rules/{id}", s.muteRule)
	m.HandleFunc("DELETE /api/v1/alert-rules/{id}", s.deleteRule)
	// engine ingest
	m.Handle("POST /api/v1/events", s.bearer(s.cfg.IngestToken, s.ingest))
	m.Handle("POST /api/v1/events/{key}/legacy", s.bearer(s.cfg.IngestToken, s.legacy))
	// worker runtime protocol
	m.Handle("GET /api/v1/runtime/tools", s.worker(s.toolDefs))
	m.Handle("GET /api/v1/runtime/llm-config", s.worker(s.llmConfig))
	m.Handle("POST /api/v1/runtime/spend", s.worker(s.recordSpend))
	m.Handle("POST /api/v1/runtime/claim", s.worker(s.claim))
	m.Handle("POST /api/v1/runtime/heartbeat", s.worker(s.heartbeat))
	m.Handle("POST /api/v1/runtime/events", s.worker(s.workerEvent))
	m.Handle("POST /api/v1/runtime/tools/call", s.worker(s.toolCall))
	m.Handle("POST /api/v1/runtime/complete", s.worker(s.complete))
	m.Handle("POST /api/v1/runtime/fail", s.worker(s.fail))
	m.Handle("POST /api/v1/runtime/cancelled", s.worker(s.cancelled))
}

// --- plumbing ---------------------------------------------------------------

func (s *Server) bearer(token string, next http.HandlerFunc) http.Handler {
	return tokenRoute{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	})}
}

// worker guards a runtime route: the token of the worker and a direct call from the same machine, so no request through
// the console reaches the route, also not in an encoded form.
func (s *Server) worker(next http.HandlerFunc) http.Handler {
	return s.bearer(s.cfg.WorkerToken, func(w http.ResponseWriter, r *http.Request) {
		if !directLocal(r) {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	})
}

// originGuard rejects browser requests from origins other than the console.
// Requests without an Origin header (curl, the engine, workers) pass.
func (s *Server) originGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && r.Method != http.MethodGet && r.Method != http.MethodHead {
			u, err := url.Parse(o)
			ok := err == nil && (u.Host == r.Host)
			for _, a := range s.cfg.AllowedOrigins {
				if err == nil && u.Host == a {
					ok = true
				}
			}
			if !ok {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "cross-origin request refused"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, v any, max int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body: " + err.Error()})
		return false
	}
	return true
}

func (s *Server) fail500(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal error"})
}

// runtimeErr maps queue sentinel errors onto the worker protocol's status codes.
func (s *Server) runtimeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, queue.ErrStale):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "stale", "detail": err.Error()})
	case errors.Is(err, queue.ErrCancelled):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "cancelled"})
	case errors.Is(err, queue.ErrForbidden):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden", "detail": err.Error()})
	case errors.Is(err, queue.ErrBudget):
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "budget", "detail": err.Error()})
	case errors.Is(err, queue.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	default:
		s.fail500(w, err)
	}
}

func pathID(r *http.Request, name string) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return n, err == nil && n > 0
}

// --- operator console -------------------------------------------------------

// swingTrades answers what the recorder's last tick left open. A failed journal is a plain error text beside an
// empty list; its cause can hold a file path, so only the log has it.
func (s *Server) swingTrades(w http.ResponseWriter, _ *http.Request) {
	trades, failed := s.cfg.Swing.Load()
	var msg *string
	if failed {
		msg = new("Swing trades unavailable: the forward test journal cannot be read or written. The api log names the cause.")
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "trades": append([]research.OpenTrade{}, trades...), "error": msg})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	out, err := s.systemState(r.Context())
	if err != nil {
		s.fail500(w, err)
		return
	}
	// the watchdog has no session and calls the api directly
	if requestUser(r) == "" && !directLocal(r) {
		out = map[string]any{"ok": true, "build": s.bld}
	}
	writeJSON(w, http.StatusOK, out)
}

// systemState is the full answer of the health route. The copilot copies single values of it.
func (s *Server) systemState(ctx context.Context) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	stats, err := s.st.Stats(ctx)
	if err != nil {
		return nil, err
	}
	agents, err := s.st.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	spent, capUSD, err := spend.Today(ctx, s.st.DB, time.Now())
	if err != nil {
		return nil, err
	}
	feed := s.cfg.FeedHealth.Load()
	var feedAge time.Duration
	if feed != nil {
		feedAge = time.Since(feed.At)
	}
	var cycles []scheduler.CycleState
	if s.cfg.Cycles {
		// a failed read reports no cycle condition instead of failing the whole health answer
		if cycles, err = scheduler.Health(ctx, s.st.DB); err != nil {
			s.log.Error("cycle health read failed", "err", err)
		}
	}
	pass := s.cfg.MonitorLastPass.AgeSeconds(time.Now())
	var monitorAge time.Duration
	if pass != nil {
		monitorAge = time.Duration(*pass * float64(time.Second))
	} else if s.cfg.MonitorLastPass != nil {
		monitorAge = time.Since(s.boot)
	}
	degraded := degradedConditions(stats.Workers, agents, spent, capUSD, feed, feedAge, monitorAge, cycles, time.Now())
	if s.cfg.SchemaNewer {
		degraded = append(degraded, degradedCondition{"schema_newer",
			"a newer version of the program changed the database; this older version can fail until the newer one runs again"})
	}
	degraded = append(degraded, s.calendarEnds(ctx, time.Now())...)
	// a failed read reports no filter condition instead of failing the whole health answer
	failing, reason, err := alert.FilterFailing(ctx, s.st.DB, time.Now())
	if err != nil {
		s.log.Error("alert filter health read failed", "err", err)
	}
	if failing {
		degraded = append(degraded, degradedCondition{"filter_failing", "The alert filter gets no usable answer. " + filterFault(reason) +
			` Alerts go out unfiltered. The card "Model of the alert filter" in Settings, tab Models, shows and changes its model.`})
	}
	out := map[string]any{"ok": true, "uptimeSeconds": int(time.Since(s.boot).Seconds()), "stats": stats, "mode": "shadow", "backup": backupStatus(s.cfg.BackupDir, time.Now()), "build": s.bld, "degraded": degraded,
		"monitor": map[string]any{"intervalSeconds": monitor.Interval.Seconds(), "lastPassAgeSeconds": pass},
		"spend":   map[string]any{"todayUsd": spent, "capUsd": capUSD}}
	return out, s.botHealth(ctx, out)
}

// calendarEnds reports the end of the trading calendar from 60 days before on, when the store has an instrument that uses
// it. A failed read reports nothing instead of failing the whole health answer.
func (s *Server) calendarEnds(ctx context.Context, now time.Time) []degradedCondition {
	last, soon := marketdata.CalendarEnds(now)
	if !soon {
		return nil
	}
	var used bool
	if err := s.st.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM instruments WHERE kind IN ('etf','stock'))`).Scan(&used); err != nil {
		s.log.Error("calendar health read failed", "err", err)
	}
	if !used {
		return nil
	}
	return []degradedCondition{{"calendar_ends", "the trading calendar of US funds and stocks ends on " + last.Format(time.DateOnly) +
		"; install a version with the next dates"}}
}

var filterStatus = regexp.MustCompile(`HTTP (\d{3})\b`)

// filterFault words the stored reason of a failed filter call as a fixed sentence. Only the number of an HTTP status
// passes through. The reason is cut after 90 characters, so the gateway texts are matched by their start.
func filterFault(reason string) string {
	var before, status string
	if strings.HasPrefix(reason, "filter error: both failed") {
		before = "Both providers failed. The second one: "
	}
	if m := filterStatus.FindStringSubmatch(reason); m != nil {
		status = m[1]
	}
	has := func(part string) bool { return strings.Contains(reason, part) }
	text := "The model call failed."
	switch {
	case status == "529" || has("[overloaded]"):
		text = "The model provider is overloaded."
	case status == "429":
		text = "The model provider accepts no more requests for now."
	case status == "401" || status == "403":
		text = "The model provider refuses the API key."
	case strings.HasPrefix(status, "5") || has("[server error]"):
		text = "The model provider has a fault."
	case status != "":
		text = "The model provider refuses the request with HTTP " + status + "."
	case has("gateway: not_conf"):
		text = "The provider of the filter is not set up."
	case has("gateway: breaker_"):
		text = "The program pauses the calls for up to one minute after five failures in a row."
	// the two stored forms only, because the address of a provider can hold the word timeout
	case has("due to timeout") || has("[timeout]"):
		text = "The model did not answer in time."
	case has("no verdict JSON") || has("[no answer]"):
		text = "The model answered without a verdict."
	}
	return before + text
}

// degradedCondition is one active pipeline problem. The watchdog pushes detail to the owner's phone, so it holds
// fixed text, runtime names and an HTTP status number only, never a raw error.
type degradedCondition struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// degradedConditions lists the active pipeline problems, at most one entry per name. It reads no clock and no database.
// spentUSD and capUSD are the current UTC day's model spend and the daily cap. feed is the candle keeper's newest
// snapshot, nil before the first one, and feedAge its age; they count whenever a snapshot exists.
// monitorAge is the time since the monitor's last clean pass, or since the api start before the first one; 0 without a monitor.
// cycles are the cycle runner's cursor rows, nil when this process runs no cycles, and now is the time to age them at.
func degradedConditions(workers []queue.WorkerInfo, agents []queue.Agent, spentUSD, capUSD float64,
	feed *marketdata.FeedSnapshot, feedAge, monitorAge time.Duration, cycles []scheduler.CycleState, now time.Time) []degradedCondition {
	out := []degradedCondition{}
	offered := map[string]bool{}
	for _, w := range workers {
		if w.Online {
			for _, rt := range w.Runtimes {
				offered[rt] = true
			}
		}
	}
	var missing []string
	for _, a := range agents {
		if a.Enabled && !offered[a.Runtime] && !slices.Contains(missing, a.Runtime) {
			missing = append(missing, a.Runtime)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		out = append(out, degradedCondition{"worker_missing", "no online worker offers runtime " + strings.Join(missing, ", ")})
	}
	if spend.CapReached(spentUSD, capUSD) {
		out = append(out, degradedCondition{"model_cap_reached",
			fmt.Sprintf("model spend $%.2f of the $%.2f daily cap; model calls are refused until 00:00 UTC", spentUSD, capUSD)})
	}
	if feed != nil {
		// a sweep slowed past 5 minutes by provider timeouts is an outage too
		var why []string
		if len(feed.Failing) > 0 {
			why = append(why, "the candle keeper could not fetch or store "+strings.Join(feed.Failing, ", "))
		}
		if feedAge > oandaSweepAge {
			why = append(why, "the candle keeper has not finished a sweep for over 5 minutes")
		}
		if len(feed.Changed) > 0 {
			why = append(why, "The prices of "+strings.ReplaceAll(strings.Join(feed.Changed, ", "), "|", " ")+
				" have changed their basis, for example after a split. Remove the instrument in Settings and add it again.")
		}
		if len(why) > 0 {
			out = append(out, degradedCondition{"feed_unreachable", strings.Join(why, "; ")})
		}
		if len(feed.Stale) > 0 {
			out = append(out, degradedCondition{"feed_age", "stored candles are more than 3 bars behind for " + strings.Join(feed.Stale, ", ")})
		}
	}
	// The limit is above a single hold-back of 60 s plus one monitor interval of 15 s. Hold-backs that follow each
	// other, of one or several instruments, can still raise the condition briefly.
	if monitorAge > 2*time.Minute {
		out = append(out, degradedCondition{"monitor_overdue",
			"the position monitor has not judged every open position for over 2 minutes; stops and targets may be missed"})
	}
	var passed, failed, late, hooks []string
	for _, c := range cycles {
		switch c.Outcome {
		case "deadline":
			passed = append(passed, c.Granularity)
		case "hook_error":
			failed = append(failed, c.Granularity)
			for _, h := range strings.Split(c.Detail, ",") {
				if h != "" && !slices.Contains(hooks, h) {
					hooks = append(hooks, h)
				}
			}
		}
		// Whole minutes as int64, so a cadence near the schema maximum cannot overflow. The longest normal gap
		// between two starts is under 2 x minutes; 2 more cover tick jitter and write waits. After a cadence
		// change the new cadence waits up to its own length for an in-phase minute. An unfinished cycle past
		// minutes + 1 outlived its deadline by over a minute. A start in the future has age 0.
		age := max(int64(now.Sub(c.StartedAt)/time.Minute), 0)
		m, limit := int64(c.Minutes), 2*int64(c.Minutes)+2
		if c.Cadence != c.Minutes {
			limit += int64(c.Cadence)
		}
		if age > limit || (!c.Finished && age > m+1) {
			late = append(late, c.Granularity)
		}
	}
	slices.Sort(hooks)
	hookFailed := "a cycle hook failed"
	if len(hooks) > 0 {
		hookFailed += " (" + strings.Join(hooks, ", ") + ")"
	}
	for _, k := range []struct {
		name  string
		grans []string
		what  string
	}{
		{"cycle_deadline", passed, "the last cycle passed its deadline"},
		{"cycle_hook_error", failed, hookFailed},
		{"cycle_overdue", late, "no cycle started or finished on time"},
	} {
		if len(k.grans) > 0 {
			slices.Sort(k.grans)
			out = append(out, degradedCondition{k.name, strings.Join(k.grans, ", ") + ": " + k.what})
		}
	}
	return out
}

// backupStamp is the folder name backup.sh writes, in local time.
const backupStamp = "20060102-150405"

// backupStatus reports the newest timestamp folder under dir that holds the .ms-backup marker.
// It ignores a folder dated after now. It never fails: a missing or unreadable dir reports a null newestAt.
func backupStatus(dir string, now time.Time) map[string]any {
	out := map[string]any{"configured": dir != "", "newestAt": nil, "ageSeconds": nil}
	if dir == "" {
		return out
	}
	entries, _ := os.ReadDir(dir)
	var newest time.Time
	for _, e := range entries {
		t, err := time.ParseInLocation(backupStamp, e.Name(), time.Local)
		if err != nil || !e.IsDir() || !t.After(newest) || t.After(now) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name(), ".ms-backup")); err == nil {
			newest = t
		}
	}
	if !newest.IsZero() {
		out["newestAt"] = newest
		out["ageSeconds"] = int(now.Sub(newest).Seconds())
	}
	return out
}

// agentWithLastRun is an agent plus its newest run, which the Runs page shows on each agent row.
type agentWithLastRun struct {
	queue.Agent
	lastRun
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	as, err := s.st.ListAgents(r.Context())
	if err != nil {
		s.fail500(w, err)
		return
	}
	rows, err := s.st.DB.QueryContext(r.Context(), `SELECT lr.agent_id, `+lastRunCols+` FROM runs lr WHERE lr.id IN (SELECT max(id) FROM runs GROUP BY agent_id)`)
	if err != nil {
		s.fail500(w, err)
		return
	}
	defer rows.Close()
	last := map[string]agentWithLastRun{}
	for rows.Next() {
		var id string
		var l agentWithLastRun
		if err := rows.Scan(append([]any{&id}, l.dest()...)...); err != nil {
			s.fail500(w, err)
			return
		}
		last[id] = l
	}
	if err := rows.Err(); err != nil {
		s.fail500(w, err)
		return
	}
	out := make([]agentWithLastRun, 0, len(as))
	for _, a := range as {
		l := last[a.ID]
		l.Agent = a
		out = append(out, l)
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (s *Server) upsertAgent(w http.ResponseWriter, r *http.Request) {
	var a queue.Agent
	if !decode(w, r, &a, 64<<10) {
		return
	}
	if a.ID == "" || a.Instrument == "" || a.Granularity == "" || (a.Runtime != "mock" && a.Runtime != "llm" && a.Runtime != spend.ClaudeCode) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "id, instrument, granularity and runtime (mock|llm|claude-code) are required"})
		return
	}
	if err := checkScope(a.Instrument, a.Granularity); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if settings.NoSignals(a.Instrument) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": settings.ErrNoSignals.Error()})
		return
	}
	if err := a.Budgets.Check(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if a.Name == "" {
		a.Name = a.ID
	}
	known := map[string]bool{}
	for _, d := range tools.Definitions() {
		known[d.Name] = true
	}
	for _, t := range a.AllowedTools {
		if !known[t] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unknown tool " + t})
			return
		}
	}
	if a.AllowedTools == nil {
		a.AllowedTools = []string{"get_snapshot", "get_portfolio", "get_recent_candles", "get_prediction"}
	}
	if err := s.st.UpsertAgent(r.Context(), a); errors.Is(err, queue.ErrUnknownStrategy) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	} else if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// checkScope applies the engine's instrument and granularity rules, so every consumer can rely on them.
func checkScope(instrument, granularity string) error {
	if !domain.InstrumentShape.MatchString(instrument) {
		return fmt.Errorf("instrument %q is not an instrument symbol", instrument)
	}
	_, err := domain.GranularityDuration(granularity)
	return err
}

func (s *Server) patchAgent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Enabled  *bool   `json:"enabled"`
		Strategy *string `json:"strategy"`
	}
	if !decode(w, r, &b, 4<<10) {
		return
	}
	if b.Enabled == nil && b.Strategy == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "enabled or strategy is required"})
		return
	}
	if b.Strategy != nil {
		// an agent may only point at a strategy that has a live version
		// db.Write runs archiving serially too, so an assignment cannot slip in
		// between the archive's "no agent uses it" check and its update
		var updated int64
		err := db.Write(r.Context(), s.st.DB, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(r.Context(), `UPDATE agents SET strategy_name=NULLIF($1,'') WHERE id=$2 AND ($1='' OR EXISTS (SELECT 1 FROM strategies WHERE name=$1 AND NOT archived))`, *b.Strategy, r.PathValue("id"))
			if err != nil {
				return err
			}
			updated, err = res.RowsAffected()
			return err
		})
		if err != nil {
			s.fail500(w, err)
			return
		}
		if updated == 0 {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown agent or strategy"})
			return
		}
	}
	if b.Enabled != nil {
		if err := s.st.SetEnabled(r.Context(), r.PathValue("id"), *b.Enabled); err != nil {
			s.runtimeErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := s.st.ListRuns(r.Context(), queue.RunFilter{Status: r.URL.Query().Get("status"), AgentID: r.URL.Query().Get("agent"), Limit: limit})
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad run id"})
		return
	}
	d, err := s.st.GetRun(r.Context(), id)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// operatorRun is the queue input for one run of one agent, from the run button or from the click on a card of the copilot.
func operatorRun(src string, a queue.Agent, payload json.RawMessage) queue.IngestInput {
	return queue.IngestInput{
		IdemKey: fmt.Sprintf("%s-%s-%d", src, a.ID, time.Now().UnixNano()), Instrument: a.Instrument, Granularity: a.Granularity,
		Event: "operator", Source: src, Trigger: "operator:" + src, Payload: payload, AgentID: a.ID,
	}
}

// triggerRun is the explicit operator research trigger. source=engine freezes the
// stored candles and the Go paper book; source=demo uses the bundled fixture.
func (s *Server) triggerRun(w http.ResponseWriter, r *http.Request) {
	var b struct {
		AgentID string `json:"agentId"`
		Source  string `json:"source"`
	}
	if !decode(w, r, &b, 4<<10) {
		return
	}
	// a misspelled source must not start a run on the stored candles
	if b.Source != "" && b.Source != "engine" && b.Source != "demo" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "source must be engine or demo"})
		return
	}
	agent, err := s.st.GetAgent(r.Context(), b.AgentID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown agent"})
		return
	}
	if settings.NoSignals(agent.Instrument) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": settings.ErrNoSignals.Error()})
		return
	}
	var payload json.RawMessage
	src := "operator"
	switch b.Source {
	case "demo":
		src = "demo"
		payload, err = demoSnapshot(agent)
	default:
		payload, err = s.operatorSnapshot(r.Context(), agent)
	}
	if errors.Is(err, marketdata.ErrStale) || marketdata.IsPricesOff(err) {
		s.failRead(w, err)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	res, err := s.st.Ingest(r.Context(), operatorRun(src, agent, payload))
	if errors.Is(err, queue.ErrSnapshotTooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": err.Error(), "hint": snapshotTooLargeHint})
		return
	}
	if err != nil {
		s.fail500(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad run id"})
		return
	}
	out, err := s.st.Cancel(r.Context(), id)
	switch {
	case errors.Is(err, queue.ErrTerminal):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "run already finished", "status": out})
	case err != nil:
		s.runtimeErr(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"result": out})
	}
}

// streamLookback is how many event ids behind the cursor each stream poll
// re-reads to catch transactions that commit out of id order.
const streamLookback = 200

// stream is a Server-Sent Events feed over the durable event log. Each frame
// carries the event id, so a reconnecting client resumes with Last-Event-ID.
// A late-committed event arrives out of id order, and a reconnect can repeat
// events sent after it. The console refetches state on each event, so a
// duplicate is harmless.
// SSE is transport only; the queue is the source of truth.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "streaming unsupported"})
		return
	}
	after := int64(-1)
	v := r.Header.Get("Last-Event-ID")
	if v == "" {
		v = r.URL.Query().Get("after")
	}
	if v != "" {
		// a malformed cursor would parse as 0 and replay the whole log
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Last-Event-ID and after must be an integer event id"})
			return
		}
		after = n
	}
	if after < 0 { // live only: start from the newest event
		st, err := s.st.Stats(r.Context())
		if err != nil {
			s.fail500(w, err)
			return
		}
		after = st.LatestEvt
	}
	// ids already visible at or below the cursor count as sent, so the lookback below resends only late commits.
	// This runs before the response starts, so a commit after the client sees the headers is never marked sent.
	sent := map[int64]bool{}
	if seen, err := s.st.EventsAfter(r.Context(), max(0, after-streamLookback), streamLookback+200); err == nil {
		for _, e := range seen {
			if e.ID <= after {
				sent[e.ID] = true
			}
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprintf(w, "retry: 2000\n: connected after=%d\n\n", after)
	fl.Flush()
	// A page that shows one instrument also asks to hear about that instrument's signals. A nil channel
	// blocks forever, so a stream without the parameter simply never receives this case.
	var sigNotice <-chan string
	if slug := r.URL.Query().Get("instrument"); slug != "" {
		if sym, ok := s.symbolForSlug(r.Context(), slug); ok {
			sub, leave := s.subscribeSignals(sym)
			defer leave()
			sigNotice = sub.ch
		}
	}
	poll := time.NewTicker(600 * time.Millisecond)
	ping := time.NewTicker(s.pingEvery)
	defer poll.Stop()
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.streamsDone:
			return
		case <-ping.C:
			if user, _ := s.sessionUser(r); user == "" { // also after a failed read; the browser then connects again
				return
			}
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case kind := <-sigNotice:
			fmt.Fprintf(w, "event: %s\ndata: {}\n\n", kind) // no id: the browser refetches, and a reconnect does too
			fl.Flush()
		case <-poll.C:
			// Event ids are allocated at INSERT and become visible at COMMIT, so
			// a multi-event transaction can commit ids below the cursor after a
			// later short one. Each poll re-reads streamLookback ids behind the
			// cursor and skips ids it already sent.
			// ponytail: an id window; a transaction that stays open while more
			// than streamLookback later ids commit is still missed.
			floor := max(0, after-streamLookback)
			evs, err := s.st.EventsAfter(r.Context(), floor, streamLookback+200)
			if err != nil {
				return
			}
			n := 0
			for _, e := range evs {
				if sent[e.ID] {
					continue
				}
				sent[e.ID] = true
				b, _ := json.Marshal(e)
				fmt.Fprintf(w, "id: %d\nevent: run\ndata: %s\n\n", e.ID, b)
				after = max(after, e.ID)
				n++
			}
			for id := range sent {
				if id <= after-streamLookback {
					delete(sent, id)
				}
			}
			if n > 0 {
				fl.Flush()
			}
		}
	}
}

// --- engine ingest ----------------------------------------------------------

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) {
	var b struct {
		IdempotencyKey string          `json:"idempotencyKey"`
		Instrument     string          `json:"instrument"`
		Granularity    string          `json:"granularity"`
		Event          string          `json:"event"`
		Payload        json.RawMessage `json:"payload"`
	}
	if !decode(w, r, &b, 512<<10) {
		return
	}
	now := time.Now()
	snap := engineEventSnapshot(b.Instrument, b.Granularity, b.Event, b.Payload)
	var m map[string]any
	if bytes.HasPrefix(bytes.TrimSpace(snap), []byte("{")) && json.Unmarshal(snap, &m) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "engine payload contains an unsupported number"})
		return
	}
	// the digest covers the producer payload only, so a replay with other enrichment still matches
	in := queue.IngestInput{IdemKey: b.IdempotencyKey, Instrument: b.Instrument, Granularity: b.Granularity, Event: b.Event, Source: "engine", Digest: queue.Digest(snap)}
	if lag := lateEventLag(m["asOf"], b.Granularity, now); lag > 0 {
		m["late"], m["lagMs"], in.NoRuns = true, lag, true
		if out, err := domain.EncodeSnapshot(m); err == nil {
			snap = out
		}
	}
	in.Payload = s.withIndicators(r.Context(), b.Instrument, b.Granularity, snap, true)
	res, err := s.st.Ingest(r.Context(), in)
	if errors.Is(err, queue.ErrSnapshotTooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": err.Error(), "hint": snapshotTooLargeHint})
		return
	}
	if errors.Is(err, queue.ErrDigestConflict) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": queue.ErrDigestConflict.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

// lateEventLag returns whole milliseconds since bar close, or zero for on-time or unparseable events.
func lateEventLag(asOf any, granularity string, now time.Time) int64 {
	str, ok := asOf.(string)
	if !ok {
		return 0
	}
	at, err := legacy.ParseTime(str)
	if err != nil {
		return 0
	}
	bar, err := domain.GranularityDuration(granularity)
	if err != nil {
		return 0
	}
	closeTime := at.Add(bar)
	if !now.After(closeTime.Add(2 * bar)) {
		return 0
	}
	// Time.Sub saturates after 292 years. Normalize fractional seconds before rounding down.
	seconds := now.Unix() - closeTime.Unix()
	nanos := now.Nanosecond() - closeTime.Nanosecond()
	return time.Unix(seconds, int64(nanos)).UnixMilli()
}

func (s *Server) legacy(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if !decode(w, r, &raw, 64<<10) {
		return
	}
	n, err := s.st.SetLegacy(r.Context(), r.PathValue("key"), raw)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": n})
}

// --- worker runtime protocol ------------------------------------------------

func (s *Server) toolDefs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tools": tools.Definitions()})
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	var b struct {
		WorkerID     string          `json:"workerId"`
		Runtimes     []string        `json:"runtimes"`
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if !decode(w, r, &b, 16<<10) {
		return
	}
	if b.WorkerID == "" || len(b.Runtimes) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "workerId and runtimes are required"})
		return
	}
	if err := s.st.RegisterWorker(r.Context(), b.WorkerID, b.Runtimes, b.Capabilities); err != nil {
		s.fail500(w, err)
		return
	}
	c, err := s.st.Claim(r.Context(), b.WorkerID, b.Runtimes)
	if err != nil {
		s.fail500(w, err)
		return
	}
	if c == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	c.Agent.Budgets = c.Agent.Budgets.WithDefaults()
	writeJSON(w, http.StatusOK, c)
}

type attemptReq struct {
	AttemptID int64 `json:"attemptId"`
	Fence     int64 `json:"fence"`
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	var b attemptReq
	if !decode(w, r, &b, 4<<10) {
		return
	}
	cancel, err := s.st.Heartbeat(r.Context(), b.AttemptID, b.Fence)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancel": cancel})
}

func (s *Server) workerEvent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		attemptReq
		Kind    string          `json:"kind"`
		Payload json.RawMessage `json:"payload"`
	}
	if !decode(w, r, &b, 64<<10) {
		return
	}
	cancel, err := s.st.AppendEvent(r.Context(), b.AttemptID, b.Fence, b.Kind, b.Payload)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancel": cancel})
}

func (s *Server) toolCall(w http.ResponseWriter, r *http.Request) {
	var b struct {
		attemptReq
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	if !decode(w, r, &b, 64<<10) {
		return
	}
	res, err := s.gw.Call(r.Context(), b.AttemptID, b.Fence, b.Name, b.Args)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	var b struct {
		attemptReq
		queue.CompleteInput
	}
	if !decode(w, r, &b, 64<<10) {
		return
	}
	out, err := s.st.Complete(r.Context(), b.AttemptID, b.Fence, b.CompleteInput)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request) {
	var b struct {
		attemptReq
		Error     string `json:"error"`
		Retryable bool   `json:"retryable"`
	}
	if !decode(w, r, &b, 16<<10) {
		return
	}
	status, err := s.st.Fail(r.Context(), b.AttemptID, b.Fence, b.Error, b.Retryable)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": status})
}

func (s *Server) cancelled(w http.ResponseWriter, r *http.Request) {
	var b attemptReq
	if !decode(w, r, &b, 4<<10) {
		return
	}
	if err := s.st.AckCancel(r.Context(), b.AttemptID, b.Fence); err != nil {
		s.runtimeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var _ = fixtures.DemoFlip

// runChart feeds the console's candle chart for one run.
func (s *Server) runChart(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad run id"})
		return
	}
	d, err := s.st.GetRun(r.Context(), id)
	if err != nil {
		s.runtimeErr(w, err)
		return
	}
	candles, source, reason, err := chartCandles(r.Context(), s.st.DB, d.Snapshot.Instrument, d.Snapshot.Granularity, d.Snapshot.Payload)
	if err != nil {
		s.failRead(w, err)
		return
	}
	out := map[string]any{"candles": candles, "source": source}
	if reason != "" {
		out["reason"] = reason
	}
	writeJSON(w, http.StatusOK, out)
}
