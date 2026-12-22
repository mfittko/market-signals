// Command api is the control-plane server: HTTP API, event stream and reaper.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mfittko/market-signals/platform/internal/alert"
	"github.com/mfittko/market-signals/platform/internal/api"
	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/evaluation"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/monitor"
	"github.com/mfittko/market-signals/platform/internal/news"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/research"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/tools"
	"github.com/mfittko/market-signals/platform/internal/watch"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	addr := flag.String("addr", env("MS_API_ADDR", "127.0.0.1:8080"), "listen address (keep it on loopback)")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	engine := flag.String("engine", env("MS_ENGINE_URL", ""), "engine base URL for read tools and operator snapshots, e.g. http://127.0.0.1:4123")
	seed := flag.Bool("seed", false, "create the default demo agents when missing")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *dbPath == "" {
		log.Error("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	worker, ingest := os.Getenv("MS_WORKER_TOKEN"), os.Getenv("MS_INGEST_TOKEN")
	if worker == "" || ingest == "" {
		log.Error("MS_WORKER_TOKEN and MS_INGEST_TOKEN must be set (scripts/dev.sh generates them)")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := start(ctx, log, *addr, *dbPath, *engine, *seed, worker, ingest)
	stop()
	// start has returned, so its deferred cleanup (database close, lock release) already ran.
	if err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// start prepares the database and the server, then hands both to run.
func start(ctx context.Context, log *slog.Logger, addr, dbPath, engine string, seed bool, worker, ingest string) error {
	// One control plane per database: a second reaper and monitor would duplicate or reap the first one's runs.
	// The OS frees the stack lock when the process ends, also on os.Exit and kill -9.
	store, release, err := db.OpenStack(ctx, dbPath, "ms-api "+addr)
	if err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	// covers the returns before run; run calls release itself after its loops stop, and a second call does nothing.
	defer release()
	st := queue.NewDB(store)
	settingsPath := os.Getenv("MS_SETTINGS")
	if settingsPath != "" {
		importSettings(ctx, st.DB, settingsPath, log)
	}
	if seed {
		if err := seedAgents(ctx, st); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	cfg := api.Config{WorkerToken: worker, IngestToken: ingest, EngineURL: engine, AllowedOrigins: parseOrigins(env("MS_ALLOWED_ORIGINS", "localhost:3000,127.0.0.1:3000")), BackupDir: os.Getenv("MS_BACKUP_DIR"), OperatorToken: os.Getenv("MS_OPERATOR_TOKEN")}
	cfg.STTBin = os.Getenv("MS_STT_BIN")
	cfg.SettingsPath = settingsPath
	home, _ := os.UserHomeDir()
	claude := runtime.FindClaude(home, os.Getenv("PATH"))
	configureChat(&cfg, st.DB, claude, log)
	maxTok, _ := strconv.Atoi(os.Getenv("MS_LLM_MAX_TOKENS"))
	gw := runtime.NewGateway(storeSource(st.DB), log)
	gw.Record = api.RecordSpend(st.DB)
	llm := &runtime.LLM{GW: gw, MaxTokens: maxTok}
	cfg.Complete, cfg.ModelConfigured = llm.Complete, gw.Configured
	cfg.MonitorLastPass = &monitor.LastPass{}
	cfg.FeedHealth = &marketdata.FeedHealth{}
	cfg.Cycles = true // health reports the cycle runner below
	cfg.Swing = &research.OpenTrades{}
	srv := api.New(cfg, st, log)
	p := plane{addr: addr, log: log, handler: srv.Handler(), reaper: func(ctx context.Context) { srv.RunReaper(ctx, 3*time.Second) }, stopStreams: srv.StopStreams, close: release}
	// after the stack lock, so one dispatcher sends per database
	d := &alert.Dispatcher{DB: st.DB, Adapters: []alert.Adapter{alert.NewPushover(st.DB)}, Log: log}
	p.deliver = func(ctx context.Context) { d.Run(ctx, 2*time.Second) }
	// after the stack lock, so one keeper fetches per database
	client := &http.Client{Timeout: 25 * time.Second}
	p.candles = (&marketdata.Keeper{Store: marketdata.PGStore{DB: st.DB}, Client: client, Log: log, Health: cfg.FeedHealth}).Run
	// after the stack lock, so one poller writes news per database
	if queries, err := news.LoadQueries(newsQueries); err != nil {
		log.Error("news poll off: the queries file does not load", "err", err)
	} else {
		p.news = (&news.Poller{DB: st.DB, Sources: &news.Sources{Client: client, Log: log}, Queries: queries, Log: log}).Run
	}
	// after the stack lock, so one runner keeps the cycle cursors per database
	zone := machineZone(os.Getenv("TZ"), "/etc/localtime", log)
	p.cycles = (&scheduler.Runner{DB: st.DB, Hooks: cycleHooks(st, gw, llm, claude, zone, log), Log: log}).Run
	mon := &monitor.Service{Store: st, Feed: monitor.EngineFeed{Eng: tools.NewEngine(engine), DB: st.DB}, Log: log, Enrich: srv.WakeEnricher(), LastPass: cfg.MonitorLastPass}
	p.monitor = func(ctx context.Context) { mon.Run(ctx, monitor.Interval) }
	// after the stack lock, so one api writes the journal
	p.pullback = pullbackLoop(os.Getenv, pullbackSpec, st.DB, zone, cfg.Swing, log)
	p.reviews = func(ctx context.Context) { evaluation.RunReviews(ctx, st.DB, log, time.Hour) }
	log.Info("control plane starting", "addr", addr, "engine", engine)
	return run(ctx, p)
}

// plane is what run starts once the database is ready. Tests inject the loops and hooks.
type plane struct {
	addr    string
	log     *slog.Logger
	handler http.Handler
	reaper  func(context.Context) // blocks until its context ends
	deliver func(context.Context) // the alert dispatcher; blocks until its context ends
	candles func(context.Context) // the candle keeper; blocks until its context ends
	news    func(context.Context) // the news poller; blocks until its context ends; nil when the queries file does not load
	cycles  func(context.Context) // the cycle runner; blocks until its context ends and its cycles return
	monitor func(context.Context) // the position monitor; blocks until its context ends
	// pullback blocks until its context ends; nil unless MS_PULLBACK_JOURNAL and MS_PULLBACK_START are set
	pullback func(context.Context)
	reviews  func(context.Context) // the weekly strategy review; blocks until its context ends
	// stopStreams ends the long-lived event streams when shutdown starts; nil when the handler has none.
	stopStreams func()
	close       func()       // runs after the loops returned
	event       func(string) // records listen, reaper, deliver, candles, news, cycles, monitor, pullback, reviews and serve in order; nil outside tests
}

// run binds first, so a taken port fails before any reaper, alert dispatcher, candle keeper, news poller, cycle runner, monitor, pullback or strategy review pass. It then starts the loops and
// serves until ctx ends or serving fails. Shutdown ends the event streams, stops accepting, lets in-flight
// requests finish within the grace period, waits for the loops, then calls close.
func run(ctx context.Context, p plane) error {
	note := func(e string) {
		if p.event != nil {
			p.event(e)
		}
	}
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	p.log.Info("control plane listening", "addr", ln.Addr().String())
	note("listen")
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	for _, l := range []struct {
		name string
		loop func(context.Context)
	}{{"reaper", p.reaper}, {"deliver", p.deliver}, {"candles", p.candles}, {"news", p.news}, {"cycles", p.cycles}, {"monitor", p.monitor}, {"pullback", p.pullback}, {"reviews", p.reviews}} {
		if l.loop == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.loop(ctx)
		}()
		note(l.name)
	}
	// Request contexts do not derive from ctx: a worker completion in flight at SIGTERM must finish its
	// database work. Only the event streams end at once, through stopStreams.
	hs := &http.Server{Handler: p.handler, ReadHeaderTimeout: 10 * time.Second}
	if p.stopStreams != nil {
		hs.RegisterOnShutdown(p.stopStreams)
	}
	served := make(chan error, 1)
	note("serve")
	go func() { served <- hs.Serve(ln) }()
	serveReturned := false
	select {
	case <-ctx.Done():
	case err = <-served:
		serveReturned = true
	}
	cancel()
	sc, c := context.WithTimeout(context.Background(), 5*time.Second)
	if hs.Shutdown(sc) != nil {
		// Timed out: drop the connections that handlers still hold.
		hs.Close()
	}
	c()
	if !serveReturned {
		// Serve closes ln only when it returns; wait so the address is free before run returns.
		err = <-served
	}
	wg.Wait()
	if p.close != nil {
		p.close()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// pullbackSpec is relative to the api's working directory, platform/, where dev.sh and the LaunchAgent start it.
const pullbackSpec = "../docs/research/experiments/pullback/spec.json"

// newsQueries is the per-instrument news queries file, relative to platform/ as pullbackSpec is.
const newsQueries = "../config/news-queries.json"

// spreadsFile is the instrument spread file of the paper bot, relative to platform/ as pullbackSpec is.
const spreadsFile = "../config/spreads.json"

// botDecisionTimeout is the model deadline of one paper bot decision, the Node decision timeout. The cycle deadline
// caps it.
const botDecisionTimeout = 3 * time.Minute

// notesRoot is the repository root, where a relative notesFile starts, relative to platform/ as pullbackSpec is.
const notesRoot = ".."

// cycleHooks are the steps of each cycle in order. The rules run first, because a slow filter or bot reply can use up
// the cycle deadline and the runner then skips the later hooks; the rules and watch hooks have their own short limit. The
// watch runs after the flips, because it judges the sent flips of the bar, and before the slow bot. The bot runs after
// the flips, as the Node cycle runs the bot of a combo after its alerts. While jobOwner.alerts is go, the flip hook makes
// the paid filter calls through gw or the claude binary; botModelCalls covers only the bot.
func cycleHooks(st *queue.Store, gw *runtime.Gateway, llm *runtime.LLM, claude string, zone *time.Location, log *slog.Logger) []scheduler.Hook {
	judge := &api.FlipJudge{DB: st.DB, Gateway: gw, Claude: runtime.NewClaudeCode(claude, gw.Record, log), Root: notesRoot, Zone: zone, Log: log, Now: time.Now}
	return []scheduler.Hook{rules.Hook(st.DB),
		alert.FlipHook(st.DB, log, &alert.Notify{Judge: judge.Decide, Location: zone}),
		watch.Hook(st.DB),
		api.BotHook(st, llm, log, spreadsFile, botDecisionTimeout, nil)}
}

// machineZone returns the IANA zone named by tz, else by the target of the zone link, else UTC with a warning. A set tz
// that does not load also logs a warning. time.Local has no name, and the filter payload needs one.
func machineZone(tz, link string, log *slog.Logger) *time.Location {
	tz = strings.TrimPrefix(tz, ":") // POSIX allows the colon before a zone name
	target, _ := os.Readlink(link)
	_, linked, _ := strings.Cut(target, "zoneinfo/")
	for _, name := range []string{tz, linked} {
		if name == "" || name == "Local" { // LoadLocation reads "" as UTC and "Local" as the unnamed local zone
			continue
		}
		if z, err := time.LoadLocation(name); err == nil {
			if tz != "" && tz != "Local" && name != tz {
				log.Warn("TZ names no known zone; alert times use the zone of the link", "tz", tz, "zone", name)
			}
			return z
		}
	}
	log.Warn("the machine zone has no IANA name; alert times use UTC", "tz", tz, "link", target, "zone", "UTC")
	return time.UTC
}

// pullbackLoop returns the prospective pullback journal loop, which ticks hourly and queues its messages in d with
// times in zone. Each tick stores the open trades in open. It returns nil, so the api makes no daily fetch, unless
// both MS_PULLBACK_JOURNAL (the journal file) and MS_PULLBACK_START (the go-live time, RFC 3339) are set, or when
// the start or the spec does not parse.
func pullbackLoop(getenv func(string) string, specPath string, d *sql.DB, zone *time.Location, open *research.OpenTrades, log *slog.Logger) func(context.Context) {
	path, from := getenv("MS_PULLBACK_JOURNAL"), getenv("MS_PULLBACK_START")
	if path == "" || from == "" {
		return nil
	}
	// a relative path resolves per checkout, which would fork the journal, its only state
	if !filepath.IsAbs(path) {
		log.Error("pullback journal off: MS_PULLBACK_JOURNAL must be an absolute path", "journal", path)
		return nil
	}
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		log.Error("pullback journal off: MS_PULLBACK_START", "err", err)
		return nil
	}
	b, err := os.ReadFile(specPath)
	if err != nil {
		log.Error("pullback journal off: spec", "err", err)
		return nil
	}
	spec, err := research.ParsePullbackSpec(b)
	if err != nil {
		log.Error("pullback journal off: spec", "err", err)
		return nil
	}
	pb := &research.Pullback{Spec: spec, Feed: &research.FXEmpire{Client: &http.Client{Timeout: 25 * time.Second}}, Journal: path, Start: start, DB: d, Zone: zone, Log: log, Open: open}
	log.Info("pullback journal on", "journal", path, "start", start)
	return func(ctx context.Context) { pb.Run(ctx, time.Hour) }
}

// importSettings mirrors the settings file into the store, so an edit of the file by hand reaches Go at the
// next api start. The engine proxy runs the same import after each console save. The mirror resets every mirrored schema key to the file. It leaves the job owner flags,
// botModelCalls and noTradeGateEnabled alone, and keeps bot while jobOwner.bot is go. A failed import is
// logged and the stored values stay.
func importSettings(ctx context.Context, d *sql.DB, path string, log *slog.Logger) {
	rep, err := settings.Import(ctx, d, path)
	if err != nil {
		log.Error("settings import failed; the stored settings stay", "file", path, "err", err)
		return
	}
	log.Info("settings imported", "file", path, "revision", rep.Revision, "changed", rep.Changed, "skipped", rep.Skipped, "notes", rep.Notes)
}

// storeSource is the control plane's model config source: it reads the settings store and today's model spend
// on every call, so grill, autogrill and news triage are refused at the daily cap too.
func storeSource(d *sql.DB) runtime.ConfigSource {
	return func(ctx context.Context) (runtime.ProviderConfig, error) { return api.CapAwareLLM(ctx, d) }
}

func seedAgents(ctx context.Context, st *queue.Store) error {
	have, err := st.ListAgents(ctx)
	if err != nil || len(have) > 0 {
		return err
	}
	tools := []string{"get_snapshot", "get_portfolio", "get_recent_candles", "get_recent_signals", "get_prediction", "schedule_followup"}
	for _, a := range []queue.Agent{
		{ID: "wti-m5-mock", Name: "WTI M5 (deterministic mock)", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "mock", AllowedTools: tools, Enabled: true},
		{ID: "wti-m5-llm", Name: "WTI M5 (LLM research)", Instrument: "WTICO/USD", Granularity: "M5", Runtime: "llm", AllowedTools: tools, Enabled: true},
	} {
		if err := st.UpsertAgent(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

// parseOrigins turns the comma-separated MS_ALLOWED_ORIGINS into host:port entries. An entry may be
// host:port or an origin such as http://host:3000; the scheme and any path are dropped.
func parseOrigins(s string) []string {
	var out []string
	for _, o := range strings.Split(s, ",") {
		o = strings.TrimSpace(o)
		if strings.Contains(o, "://") {
			if u, err := url.Parse(o); err == nil {
				o = u.Host
			}
		} else if i := strings.IndexByte(o, '/'); i >= 0 {
			o = o[:i]
		}
		if o != "" {
			out = append(out, o)
		}
	}
	return out
}
