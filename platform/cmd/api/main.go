// Command api is the control-plane server: HTTP API, event stream and reaper.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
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
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/monitor"
	"github.com/mfittko/market-signals/platform/internal/news"
	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/research"
	"github.com/mfittko/market-signals/platform/internal/rules"
	"github.com/mfittko/market-signals/platform/internal/runtime"
	"github.com/mfittko/market-signals/platform/internal/scheduler"
	"github.com/mfittko/market-signals/platform/internal/spend"
	"github.com/mfittko/market-signals/platform/internal/watch"
	"github.com/mfittko/market-signals/platform/migrations"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	addr := flag.String("addr", env("MS_API_ADDR", "127.0.0.1:8080"), "listen address (an address that is not loopback needs MS_LOGIN)")
	dbPath := flag.String("db", os.Getenv("MS_DB_PATH"), "SQLite database file (default $MS_DB_PATH)")
	seed := flag.Bool("seed", false, "create the default demo agents when missing")
	var recoverFor *string // set by the option, so an empty name never starts an api
	flag.Func("recovery-code", "remove the authenticator of this login `name`, end its sessions, print a new recovery code and exit", func(name string) error {
		recoverFor = &name
		return nil
	})
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if *dbPath == "" {
		log.Error("MS_DB_PATH or -db must name the SQLite database file")
		os.Exit(2)
	}
	if recoverFor != nil {
		os.Exit(recoveryCode(context.Background(), *dbPath, *recoverFor, os.Stdout, os.Stderr))
	}
	worker, ingest := os.Getenv("MS_WORKER_TOKEN"), os.Getenv("MS_INGEST_TOKEN")
	if worker == "" || ingest == "" {
		log.Error("MS_WORKER_TOKEN and MS_INGEST_TOKEN must be set (scripts/dev.sh generates them)")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := start(ctx, log, *addr, *dbPath, *seed, worker, ingest)
	stop()
	// start has returned, so its deferred cleanup (database close, lock release) already ran.
	if err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// recoveryCode prints a new recovery code for the login name and returns the exit code. It takes no stack lock, so it
// works beside a running api.
func recoveryCode(ctx context.Context, dbPath, name string, out, errOut io.Writer) int {
	login := os.Getenv("MS_LOGIN")
	code, err := api.RecoveryCode(ctx, dbPath, name, login)
	if err != nil {
		fmt.Fprintln(errOut, "error: no recovery code was created:", err)
		return 1
	}
	fmt.Fprintln(out, code)
	if login == "" {
		fmt.Fprintf(errOut, "MS_LOGIN is not set here; the code is for the login name %q\n", name)
	}
	return 0
}

// consoleLogin parses the value of MS_LOGIN and refuses to serve addr without a login unless it is a loopback address.
func consoleLogin(value, addr string) (api.Login, error) {
	login, err := api.ParseLogin(value)
	if err != nil || login != (api.Login{}) {
		return login, err
	}
	host, _, _ := net.SplitHostPort(addr)
	if ip, err := netip.ParseAddr(host); host != "localhost" && (err != nil || !ip.IsLoopback()) {
		return login, fmt.Errorf("the listen address %q is not a loopback address with a port, and no login is configured; set MS_LOGIN=<name>:<password>, or listen on loopback such as 127.0.0.1:8080", addr)
	}
	return login, nil
}

// start prepares the database and the server, then hands both to run.
func start(ctx context.Context, log *slog.Logger, addr, dbPath string, seed bool, worker, ingest string) error {
	login, err := consoleLogin(os.Getenv("MS_LOGIN"), addr)
	if err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	// One control plane per database: a second reaper and monitor would duplicate or reap the first one's runs.
	// The OS frees the stack lock when the process ends, also on os.Exit and kill -9.
	store, release, err := db.OpenStack(ctx, dbPath, "ms-api "+addr)
	if err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	// covers the returns before run; run calls release itself after its loops stop, and a second call does nothing.
	defer release()
	newer, err := db.SchemaNewer(ctx, store, migrations.SQLite)
	if err != nil {
		return fmt.Errorf("read the schema version: %w", err)
	}
	if newer {
		log.Warn("a newer version of the program changed the database; run the newer version again or restore a backup")
	}
	if err := firstContent(ctx, store, candleSymbols, log); err != nil {
		log.Error("the first content is not complete; repair the cause and restart the api", "err", err)
	}
	st := queue.NewDB(store)
	if seed {
		if err := seedAgents(ctx, st); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	cfg := api.Config{WorkerToken: worker, IngestToken: ingest, AllowedOrigins: parseOrigins(env("MS_ALLOWED_ORIGINS", "localhost:3000,127.0.0.1:3000")), BackupDir: os.Getenv("MS_BACKUP_DIR"), OperatorToken: os.Getenv("MS_OPERATOR_TOKEN"), Login: login}
	cfg.STTBin, cfg.SpreadsFile = os.Getenv("MS_STT_BIN"), spreadsFile
	home, _ := os.UserHomeDir()
	claude := runtime.FindClaude(home, os.Getenv("PATH"))
	cfg.ClaudeBin = claude
	configureChat(&cfg, st.DB, claude, log)
	maxTok, _ := strconv.Atoi(os.Getenv("MS_LLM_MAX_TOKENS"))
	gw := runtime.NewGateway(storeSource(st.DB), log)
	gw.Record = api.RecordSpend(st.DB)
	llm := &runtime.LLM{GW: gw, MaxTokens: maxTok}
	cfg.Complete, cfg.ModelConfigured = llm.Complete, gw.Configured
	cfg.MonitorLastPass = &monitor.LastPass{}
	cfg.FeedHealth = &marketdata.FeedHealth{}
	cfg.BotSkips = new(sync.Map)
	cfg.Cycles = true // health reports the cycle runner below
	cfg.SchemaNewer = newer
	cfg.Swing = &research.OpenTrades{}
	client := &http.Client{Timeout: 25 * time.Second} // the charts and the live price set a shorter limit per request
	// one set for the whole program, because the source of Alpaca holds its one request limit
	cfg.Feeds = marketdata.NewFeeds(st.DB, marketdata.Oanda{Client: client}, marketdata.NewAlpacaSource(marketdata.StoredAlpacaKey(st.DB), nil, log))
	poller := &news.Poller{DB: st.DB, Sources: &news.Sources{Client: client, Log: log}, Log: log, GDELT: new(news.Throttle)}
	cfg.ChatTools.Sentinel = sentinelNews(poller)
	keepSlowSources(cfg.ChatTools, poller, http.DefaultClient) // the limit of client is too short for the large archive
	srv := api.New(cfg, st, log)
	srv.WarnWithoutAuthenticator(ctx)
	p := plane{addr: addr, log: log, handler: srv.Handler(), reaper: func(ctx context.Context) { srv.RunReaper(ctx, 3*time.Second) }, stopStreams: srv.StopStreams, waitSession: srv.WaitVoice, close: release}
	// after the stack lock, so one dispatcher sends per database
	d := &alert.Dispatcher{DB: st.DB, Adapters: []alert.Adapter{alert.NewPushover(st.DB)}, Log: log}
	p.deliver = func(ctx context.Context) { d.Run(ctx, 2*time.Second) }
	// after the stack lock, so one keeper fetches per database
	p.candles = candleKeeper(st.DB, cfg, log).Run
	// after the stack lock, so one poller writes news per database
	if poller.Queries, err = news.LoadQueries(newsQueries); err != nil {
		log.Error("news poll off: the queries file does not load", "err", err)
	}
	p.news = poller.Run // without queries, it still reads FXEmpire and Truth Social
	// after the stack lock, so one runner keeps the cycle cursors per database
	zone := machineZone(os.Getenv("TZ"), "/etc/localtime", log)
	p.cycles = (&scheduler.Runner{DB: st.DB, Hooks: cycleHooks(st, gw, llm, claude, zone, log, cfg.BotSkips), Log: log}).Run
	mon := &monitor.Service{Store: st, Feed: monitor.EngineFeed{DB: st.DB}, Log: log, Enrich: srv.WakeEnricher(), LastPass: cfg.MonitorLastPass}
	p.monitor = func(ctx context.Context) { mon.Run(ctx, monitor.Interval) }
	// after the stack lock, so one api writes the journal
	p.pullback = pullbackLoop(os.Getenv, pullbackSpec, st.DB, zone, cfg.Swing, log)
	p.reviews = func(ctx context.Context) { evaluation.RunReviews(ctx, st.DB, log, time.Hour) }
	p.alpaca = srv.RunAlpaca // after the stack lock, so one loop writes the Alpaca record per database
	p.prices = func(ctx context.Context) { spend.RunPrices(ctx, client, log) }
	log.Info("control plane starting", "addr", addr)
	return run(ctx, p)
}

// candleKeeper is the keeper of the program.
func candleKeeper(d *sql.DB, cfg api.Config, log *slog.Logger) *marketdata.Keeper {
	return &marketdata.Keeper{Store: marketdata.PGStore{DB: d}, Feeds: cfg.Feeds, Log: log, Health: cfg.FeedHealth}
}

// plane is what run starts once the database is ready. Tests inject the loops and hooks.
type plane struct {
	addr    string
	log     *slog.Logger
	handler http.Handler
	reaper  func(context.Context) // blocks until its context ends
	deliver func(context.Context) // the alert dispatcher; blocks until its context ends
	candles func(context.Context) // the candle keeper; blocks until its context ends
	news    func(context.Context) // the news poller; blocks until its context ends
	cycles  func(context.Context) // the cycle runner; blocks until its context ends and its cycles return
	monitor func(context.Context) // the position monitor; blocks until its context ends
	// pullback blocks until its context ends; nil unless MS_PULLBACK_JOURNAL and MS_PULLBACK_START are set
	pullback func(context.Context)
	reviews  func(context.Context) // the weekly strategy review; blocks until its context ends
	alpaca   func(context.Context) // the watch of the Alpaca test account, which also sends its waiting order; blocks until its context ends
	prices   func(context.Context) // the daily read of the LiteLLM price list; blocks until its context ends
	// stopStreams ends the long-lived event streams and the voice session when shutdown starts; nil when the handler has none.
	stopStreams func()
	// waitSession blocks until the voice session has stored its last row or its context ends; nil when the handler has none.
	waitSession func(context.Context)
	close       func()       // runs after the loops returned
	event       func(string) // records listen, reaper, deliver, candles, news, cycles, monitor, pullback, reviews, alpaca, prices and serve in order; nil outside tests
}

// run binds first, so a taken port fails before any reaper, alert dispatcher, candle keeper, news poller, cycle runner, monitor, pullback, strategy review, Alpaca pass or read of the model prices. It then starts the loops and
// serves until ctx ends or serving fails. Shutdown ends the event streams and the voice session, stops accepting, lets
// in-flight requests and that session finish within the grace period, waits for the loops, then calls close.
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
	}{{"reaper", p.reaper}, {"deliver", p.deliver}, {"candles", p.candles}, {"news", p.news}, {"cycles", p.cycles}, {"monitor", p.monitor}, {"pullback", p.pullback}, {"reviews", p.reviews}, {"alpaca", p.alpaca}, {"prices", p.prices}} {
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
	// database work. Only the event streams and the voice session end at once, through stopStreams.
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
	if p.waitSession != nil {
		p.waitSession(sc)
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

// spreadsFile is the instrument spread file of the paper bot and of the paper preview, relative to platform/ as pullbackSpec is.
const spreadsFile = "../config/spreads.json"

// candleSymbols is the instrument list of a new database, relative to platform/ as pullbackSpec is.
const candleSymbols = "../config/candle-symbols.json"

// firstBalance is the starting balance of the paper account of a new database.
const firstBalance = 10000

// botDecisionTimeout is the model deadline of one paper bot decision, the Node decision timeout. The cycle deadline
// caps it.
const botDecisionTimeout = 3 * time.Minute

// notesRoot is the repository root, where a relative notesFile starts, relative to platform/ as pullbackSpec is.
const notesRoot = ".."

// cycleHooks are the steps of each cycle in order. The rules run first, because a slow filter or bot reply can use up
// the cycle deadline and the runner then skips the later hooks; the rules and watch hooks have their own short limit. The
// watch runs after the flips, because it judges the flips of the bar, and before the slow bot. The bot runs after
// the flips, as the Node cycle runs the bot of a combo after its alerts. The flip hook makes
// the paid filter calls through a gateway of its own or the claude binary; botModelCalls covers only the bots. The flips of
// Alpaca and then its bots come last, so they never hold up a message or a bot of oanda. Both bot hooks store their skips
// in skips.
func cycleHooks(st *queue.Store, gw *runtime.Gateway, llm *runtime.LLM, claude string, zone *time.Location, log *slog.Logger, skips *sync.Map) []scheduler.Hook {
	// Each flip hook and the bots of Alpaca have own breakers, so neither an overloaded bot model nor the failed calls of
	// Alpaca, which the cycle deadline can cut off, block the filter or a bot of oanda.
	own := func(source runtime.ConfigSource) *runtime.Gateway {
		g := runtime.NewGateway(source, log)
		g.Record, g.HTTP = gw.Record, gw.HTTP
		return g
	}
	notify := func() *alert.Notify {
		// the judge sets the source of its gateway
		judge := &api.FlipJudge{DB: st.DB, Gateway: own(nil), Claude: runtime.NewClaudeCode(claude, gw.Record, log), Root: notesRoot, Zone: zone, Log: log, Now: time.Now}
		return &alert.Notify{Judge: judge.Decide, Location: zone}
	}
	return []scheduler.Hook{rules.Hook(st.DB),
		alert.FlipHook(st.DB, log, notify()),
		watch.Hook(st.DB),
		api.BotHook(st, llm, log, skips, spreadsFile, botDecisionTimeout, nil),
		alert.AlpacaFlipHook(st.DB, log, notify()),
		api.AlpacaBotHook(st, &runtime.LLM{GW: own(gw.Source), MaxTokens: llm.MaxTokens}, log, skips, spreadsFile, botDecisionTimeout, nil)}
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

// storeSource is the control plane's model config source: it reads the settings store and today's model spend
// on every call, so grill, autogrill and news triage are refused at the daily cap too.
func storeSource(d *sql.DB) runtime.ConfigSource {
	return func(ctx context.Context) (runtime.ProviderConfig, error) { return api.CapAwareLLM(ctx, d) }
}

// firstContent gives a database without instruments a paper account, if it has none, and the instruments of the list at
// path. The instruments come last, so the next start finishes the work after a crash. A database with an instrument gets
// no write.
func firstContent(ctx context.Context, d *sql.DB, path string, log *slog.Logger) error {
	var filled bool
	if err := d.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM instruments)`).Scan(&filled); err != nil || filled {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var list struct {
		Markets map[string][]struct{ Symbol, Name string }
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	rows := map[string][2]string{} // symbol to name and market
	for market, instruments := range list.Markets {
		for _, i := range instruments {
			if strings.TrimSpace(i.Symbol) == "" || strings.TrimSpace(i.Name) == "" {
				return fmt.Errorf("%s: an entry of %q has no symbol or no name", path, market)
			}
			if _, ok := rows[i.Symbol]; ok {
				return fmt.Errorf("%s: the symbol %q is listed twice", path, i.Symbol)
			}
			rows[i.Symbol] = [2]string{i.Name, market}
		}
	}
	if len(rows) == 0 {
		return fmt.Errorf("%s: the list is empty", path)
	}
	if err := ledger.Seed(ctx, d, firstBalance, time.Now()); err != nil {
		return err
	}
	if err := db.Write(ctx, d, func(tx *sql.Tx) error {
		for symbol, r := range rows {
			if _, err := tx.ExecContext(ctx, `INSERT INTO instruments (symbol, name, market) VALUES ($1, $2, $3)`, symbol, r[0], r[1]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	log.Info("filled an empty database with instruments and, if it had none, a paper account", "instruments", len(rows))
	return nil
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
