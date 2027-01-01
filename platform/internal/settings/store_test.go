package settings_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/db"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

func load(t *testing.T, pool *sql.DB) settings.Snapshot {
	t.Helper()
	snap, err := settings.Load(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func revisionKeys(t *testing.T, pool *sql.DB) [][]string {
	t.Helper()
	rows, err := pool.Query(`SELECT keys FROM settings_revisions ORDER BY revision`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		var raw []byte
		var k []string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWriteStoresOnlyChanges(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	patch := map[string]any{
		"provider": "openai", "OPENAI_API_KEY": "sk-fake-1", "port": float64(8787), "watchers": "WTICO/USD|M5", "keepFresh": "1",
		"bot": map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true, "strategyName": "flip"}}},
	}
	first, changed, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil)
	if err != nil || first.Revision != 1 || len(changed) != 6 {
		t.Fatalf("first write: %+v %v %v", first, changed, err)
	}
	before := load(t, pool)

	again, changed, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil)
	// the console reads the list, so it must be [] and never null
	if err != nil || again.Revision != 1 || string(mustJSON(changed)) != "[]" {
		t.Fatalf("the same write again: %+v %v %v", again, changed, err)
	}
	if after := load(t, pool); !reflect.DeepEqual(after, before) {
		t.Fatalf("the store changed: %+v, was %+v", after, before)
	}

	// One key changes and one is cleared: the next revision names exactly those two.
	patch["OPENAI_API_KEY"], patch["keepFresh"] = "sk-fake-2", nil
	third, changed, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil)
	if err != nil || third.Revision != 2 || !slices.Equal(changed, []string{"OPENAI_API_KEY", "keepFresh"}) {
		t.Fatalf("delta write: %+v %v %v", third, changed, err)
	}
	keys := revisionKeys(t, pool)
	if len(keys) != 2 || !slices.Equal(keys[1], []string{"OPENAI_API_KEY", "keepFresh"}) {
		t.Fatalf("revisions: %v", keys)
	}
	if v := load(t, pool).Values; v["OPENAI_API_KEY"] != "sk-fake-2" || v["keepFresh"] != nil {
		t.Fatalf("stored after delta: %v", v)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func TestRefusedWriteChangesNothing(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []map[string]any{
		{"port": float64(9000), "unknownKey": "x"}, // unknown key
		{"port": "9000"},                       // wrong type
		{"port": float64(9000), "piBin": "pi"}, // path key over HTTP
		{"model": "/usr/local/bin/model"},      // path value over HTTP
		{"botModelCalls": true},                // operator-only key
	} {
		if _, _, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil); !errors.Is(err, settings.ErrInvalid) {
			t.Fatalf("%v: got %v, want ErrInvalid", patch, err)
		}
	}
	snap := load(t, pool)
	if snap.Revision != 1 || snap.Values["port"] != float64(8787) || len(snap.Values) != 1 {
		t.Fatalf("state changed: %+v", snap)
	}
}

func TestAStoredKeyWithoutASchemaSurvivesALoadAndAWrite(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO settings (key, value, revision) SELECT 'goneKey', 'true', max(revision) FROM settings_revisions`); err != nil {
		t.Fatal(err)
	}
	if snap := load(t, pool); snap.Values["goneKey"] != true {
		t.Fatalf("the load drops the key: %+v", snap)
	}
	if _, changed, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(9000)}, nil); err != nil || !slices.Equal(changed, []string{"port"}) {
		t.Fatalf("changed %v, %v", changed, err)
	}
	if snap := load(t, pool); snap.Revision != 2 || !reflect.DeepEqual(snap.Values, map[string]any{"port": float64(9000), "goneKey": true}) {
		t.Fatalf("after the write: %+v", snap)
	}
}

func TestTheValueColumnRefusesANonJSONValue(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `UPDATE settings SET value = 'not json' WHERE key = 'port'`); err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("got %v, want a CHECK error", err)
	}
	if snap := load(t, pool); snap.Values["port"] != float64(8787) {
		t.Fatalf("the stored value changed: %+v", snap)
	}
}

func TestMaskedSecretKeepsStoredValue(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"OPENAI_API_KEY": "sk-fake"}, nil); err != nil {
		t.Fatal(err)
	}
	snap, changed, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"OPENAI_API_KEY": settings.Mask}, nil)
	if err != nil || len(changed) != 0 || snap.Revision != 1 || snap.Values["OPENAI_API_KEY"] != "sk-fake" {
		t.Fatalf("%+v %v %v", snap, changed, err)
	}
}

func TestBotWithoutWatcherPairIsRefusedInTheTransaction(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	enable := map[string]any{"bot": map[string]any{"bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": true}}}}
	_, _, err := settings.Write(ctx, pool, settings.FromAPI, enable, nil)
	var pe settings.PairError
	if !errors.As(err, &pe) || !slices.Equal(pe.Pairs, []string{"XAU/USD|H1"}) {
		t.Fatalf("got %v", err)
	}
	if snap := load(t, pool); snap.Revision != 1 || snap.Values["bot"] != nil {
		t.Fatalf("state changed: %+v", snap)
	}
	// Dropping the pair under an enabled bot is refused the same way.
	enable["watchers"] = "WTICO/USD|M5,XAU/USD|H1"
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, enable, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); !errors.As(err, &pe) {
		t.Fatalf("removing the pair: got %v", err)
	}
}

func TestWriteTxBelongsToTheTransactionOfTheCaller(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"watchers": "WTICO/USD|M5"}, nil); err != nil {
		t.Fatal(err)
	}
	before, undone := load(t, pool), errors.New("undone")
	enable := map[string]any{"bot": map[string]any{"bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": true}}}}
	for _, tc := range []struct {
		patch map[string]any
		want  error
	}{{map[string]any{"mutedPairs": "WTICO/USD|M5"}, nil}, {map[string]any{"oandaHidden": []any{"XAU/USD"}}, nil}, {enable, settings.PairError{Pairs: []string{"XAU/USD|H1"}}}, {map[string]any{"port": "x"}, settings.ErrInvalid}} {
		var got error
		if err := db.Write(ctx, pool, func(tx *sql.Tx) error {
			_, _, got = settings.WriteTx(ctx, tx, settings.FromAPI, tc.patch, nil)
			return undone
		}); err != undone {
			t.Fatal(err)
		}
		if !errors.Is(got, tc.want) && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v: got %v, want %v", tc.patch, got, tc.want)
		}
		if after := load(t, pool); !reflect.DeepEqual(after, before) {
			t.Errorf("%v: stored %+v, was %+v", tc.patch, after, before)
		}
	}
}

func TestInstrumentChangeUnderAFallbackWatchedBotIsRefused(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	// No watchers: the engine watches instrument|granularity, so the bot's pair is XAU/USD|H1.
	seed := map[string]any{
		"instrument": "XAU/USD", "granularity": "H1",
		"bot": map[string]any{"bots": map[string]any{"XAU/USD|H1": map[string]any{"enabled": true}}},
	}
	if _, _, err := settings.Write(ctx, pool, settings.FromAPI, seed, nil); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []map[string]any{{"instrument": "BCO/USD"}, {"granularity": "M5"}} {
		var pe settings.PairError
		if _, _, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil); !errors.As(err, &pe) || !slices.Equal(pe.Pairs, []string{"XAU/USD|H1"}) {
			t.Fatalf("%v: got %v", patch, err)
		}
	}
	if snap := load(t, pool); snap.Revision != 1 || snap.Values["instrument"] != "XAU/USD" || snap.Values["granularity"] != "H1" {
		t.Fatalf("state changed: %+v", snap)
	}
}

func TestOnlyAWatchedPairOfAlpacaFromM5ToM30GetsABotAndNoneIsTheDefault(t *testing.T) {
	if settings.ErrNoSignals.Error() != "This is not available yet for Alpaca instruments. Signal alerts, the chart and the price work." {
		t.Errorf("the refusal is %q", settings.ErrNoSignals)
	}
	if settings.AlpacaNoBot.Error() != "This pair cannot have a paper bot. For an Alpaca instrument, choose M5, M15 or M30, or choose another instrument." {
		t.Errorf("the refusal of a bot is %q", settings.AlpacaNoBot)
	}
	bots := func(pair string, entry map[string]any) map[string]any {
		return map[string]any{"bots": map[string]any{pair: entry}}
	}
	off, on := map[string]any{"enabled": false}, map[string]any{"enabled": true}
	flat := func(enabled bool, watchers string) map[string]any {
		return map[string]any{"bot": map[string]any{"enabled": enabled, "watchers": watchers}}
	}
	pool, ctx := testutil.DB(t), t.Context()
	write := func(patch map[string]any) error {
		_, _, err := settings.Write(ctx, pool, settings.FromAPI, patch, nil)
		return err
	}
	if err := write(map[string]any{"watchers": "WTICO/USD|M5"}); err != nil {
		t.Fatal(err)
	}
	before := load(t, pool)
	for name, c := range map[string]struct {
		patch map[string]any
		want  error
	}{
		"a pair of all exchanges":     {map[string]any{"watchers": "ALA/SPY|M5"}, settings.ErrNoSignals},
		"small letters and spaces":    {map[string]any{"watchers": "WTICO/USD|M5, alp / spy"}, settings.ErrNoSignals},
		"a bot in M1 that is off":     {map[string]any{"bot": bots("ALP/SPY|M1", off)}, settings.AlpacaNoBot},
		"a bot in H1":                 {map[string]any{"bot": bots("ALP/SPY|H1", off)}, settings.AlpacaNoBot},
		"a bot of all exchanges":      {map[string]any{"bot": bots("ALA/SPY|M5", on), "watchers": "ALA/SPY|M5"}, settings.AlpacaNoBot},
		"a bot of Massive":            {map[string]any{"bot": bots("MAS/SPY|M5", off)}, settings.AlpacaNoBot},
		"a bot in small letters":      {map[string]any{"bot": bots("alp/spy|M5", off)}, settings.AlpacaNoBot},
		"a flat bot in M1":            {map[string]any{"bot": map[string]any{"enabled": true, "watchers": "ALP/SPY|M1"}}, settings.AlpacaNoBot},
		"the default pair":            {map[string]any{"instrument": "ALP/SPY", "watchers": ""}, settings.ErrNoSignals},
		"the default beside watchers": {map[string]any{"instrument": "ALP/SPY"}, settings.ErrNoSignals},
	} {
		if err := write(c.patch); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	var unwatched settings.PairError
	if err := write(map[string]any{"bot": bots("ALP/SPY|M5", on)}); !errors.As(err, &unwatched) || !slices.Equal(unwatched.Pairs, []string{"ALP/SPY|M5"}) {
		t.Errorf("a bot without its watched pair: %v", err)
	}
	if after := load(t, pool); !reflect.DeepEqual(after, before) {
		t.Errorf("stored %+v, was %+v", after, before)
	}

	// the entries of an older store block no other change, and they can be removed or switched off
	testutil.StoreSettings(t, pool, map[string]any{"watchers": "WTICO/USD|M5,ALP/SPY|M1,ALP/SPY|M5", "bot": bots("ALP/SPY|M1", on)})
	for _, step := range []struct {
		patch map[string]any
		want  error
	}{
		{map[string]any{"watchers": "WTICO/USD|M5,ALP/SPY|M1,ALP/SPY|M5,XAU/USD|M5"}, nil},
		{map[string]any{"bot": bots("ALP/SPY|M1", map[string]any{"enabled": true, "allocationPct": 5.0})}, settings.AlpacaNoBot},
		{map[string]any{"bot": bots("ALP/SPY|M1", off)}, nil},
		{map[string]any{"bot": bots("ALP/SPY|M1", on)}, settings.AlpacaNoBot},
		{map[string]any{"bot": bots("ALP/SPY| M5", off)}, nil},
		{map[string]any{"bot": bots("ALP/SPY| M5", on)}, nil},
		{map[string]any{"bot": bots("ALP/SPY|M30", off)}, nil},
		// a flat bot with an empty list trades every watched pair
		{flat(true, ""), settings.AlpacaFlatBot},
		{flat(true, "WTICO/USD|M5"), nil},
		{flat(true, " "), settings.AlpacaFlatBot},
		{flat(true, "WTICO/USD|M5,ALP/SPY|M5"), nil},
		{flat(false, ""), nil},
		{flat(true, ""), settings.AlpacaFlatBot},
		{map[string]any{"bot": nil}, nil},
		{map[string]any{"bot": map[string]any{"enabled": true}}, settings.AlpacaFlatBot},
		{map[string]any{"watchers": "WTICO/USD|M5"}, nil},
		{flat(true, ""), nil},
		{map[string]any{"bot": nil}, nil},
		{map[string]any{"watchers": "WTICO/USD|M5,ALP/SPY|M5"}, settings.AlpacaMissing},
	} {
		if err := write(step.patch); !errors.Is(err, step.want) {
			t.Errorf("%v: %v, want %v", step.patch, err, step.want)
		}
	}

	// a flat bot of an older store that names a fund in M1
	for _, was := range []bool{true, false} {
		testutil.StoreSettings(t, pool, flat(was, "WTICO/USD|M5,ALP/SPY|M1"))
		more := flat(true, "WTICO/USD|M5,ALP/SPY|M1")
		more["bot"].(map[string]any)["riskPct"] = 2.0
		var want error = settings.AlpacaNoBot
		if was { // a bot that is on already can change its other fields
			want = nil
		}
		if err := write(more); !errors.Is(err, want) {
			t.Errorf("a flat bot that was on %t: %v, want %v", was, err, want)
		}
		if err := write(flat(false, "WTICO/USD|M5,ALP/SPY|M1")); err != nil {
			t.Errorf("switching a flat bot off: %v", err)
		}
	}
}

func TestThePairOfAnEnabledFlatBotStaysWatched(t *testing.T) {
	flat := func(watchers any) map[string]any { return map[string]any{"enabled": true, "watchers": watchers} }
	with := func(bots any) map[string]any { return map[string]any{"enabled": true, "bots": bots} }
	off := map[string]any{"enabled": false}
	unwatch := map[string]any{"watchers": "XAU/USD|H1"}
	for name, tc := range map[string]struct {
		bot, patch map[string]any
		refused    []string // empty means the write is allowed
	}{
		"its named pair":              {flat("BTC/USD|M5, WTICO/USD | M5"), unwatch, []string{"WTICO/USD|M5"}},
		"no bot.watchers":             {map[string]any{"enabled": true}, unwatch, []string{"WTICO/USD|M5"}},
		"blank bot.watchers":          {flat(" "), unwatch, []string{"WTICO/USD|M5"}},
		"every pair by a cleared key": {flat(nil), map[string]any{"watchers": ""}, []string{"WTICO/USD|M5", "XAU/USD|H1"}},
		"null bots":                   {with(nil), unwatch, []string{"WTICO/USD|M5"}},
		"another named pair":          {flat("XAU/USD|H1"), unwatch, nil},
		"a name without a timeframe":  {flat("WTICO/USD"), unwatch, nil}, // ResolveBotFor adds no default timeframe
		"only separators":             {flat(","), unwatch, nil},
		"empty bots":                  {with(map[string]any{}), unwatch, nil},
		"a disabled per-combo bot":    {with(map[string]any{"WTICO/USD|M5": off}), unwatch, nil},
		"a disabled bot":              {off, unwatch, nil},
		"switched off in the write":   {flat(nil), map[string]any{"watchers": "XAU/USD|H1", "bot": off}, nil},
		"switched on in the write":    {off, map[string]any{"watchers": "XAU/USD|H1", "bot": flat(nil)}, []string{"WTICO/USD|M5"}},
		"switched on, unwatched pair": {off, map[string]any{"bot": flat("BTC/USD|M5")}, nil},
		"an unrelated edit":           {flat("BTC/USD|M5"), map[string]any{"port": float64(9000)}, nil},
		"an added pair":               {flat(nil), map[string]any{"watchers": "WTICO/USD,XAU/USD|H1,BTC/USD|M5"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			// The list comes first, because it replaces the default pair, which an enabled flat bot would hold.
			for _, seed := range []map[string]any{{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, {"bot": tc.bot}} {
				if _, _, err := settings.Write(ctx, d, settings.FromAPI, seed, nil); err != nil {
					t.Fatal(err)
				}
			}
			before := load(t, d)
			_, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil)
			if len(tc.refused) == 0 {
				if err != nil || load(t, d).Revision != before.Revision+1 {
					t.Fatalf("got %v, want the write stored", err)
				}
				return
			}
			var pe settings.PairError
			if !errors.As(err, &pe) || !slices.Equal(pe.Pairs, tc.refused) {
				t.Fatalf("got %v, want %v refused", err, tc.refused)
			}
			if after := load(t, d); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
			}
		})
	}
}

// openPosition books a paper position; an empty timeframe stores none.
func openPosition(t *testing.T, d *sql.DB, key, instrument, gran string) int64 {
	t.Helper()
	in := ledger.OpenInput{Instrument: instrument, Side: "long", Notional: 10, Price: 100, Leverage: 1, Stop: 90}
	if gran != "" {
		in.Granularity = &gran
	}
	at := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	if err := ledger.Seed(t.Context(), d, 1000, at); err != nil {
		t.Fatal(err)
	}
	id, err := ledger.Open(t.Context(), d, key, in, at)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestThePairOfAnOpenPositionStaysWatched(t *testing.T) {
	list := map[string]any{"watchers": "WTICO/USD|M5,WTICO/USD|H1,XAU/USD|H1"}
	fallback := map[string]any{"instrument": "XAU/USD", "granularity": "H1"}
	for name, tc := range map[string]struct {
		seed             map[string]any
		instrument, gran string
		patch            map[string]any
		held             []string // empty means the write is allowed
	}{
		"its pair":                   {list, "WTICO/USD", "M5", map[string]any{"watchers": "WTICO/USD|H1,XAU/USD|H1"}, []string{"WTICO/USD|M5"}},
		"another timeframe":          {list, "WTICO/USD", "M5", map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, nil},
		"no timeframe, one pair":     {list, "WTICO/USD", "", map[string]any{"watchers": "WTICO/USD|H1,XAU/USD|H1"}, []string{"WTICO/USD|M5"}},
		"no timeframe, both pairs":   {list, "WTICO/USD", "", map[string]any{"watchers": "XAU/USD|H1"}, []string{"WTICO/USD|H1", "WTICO/USD|M5"}},
		"no timeframe, other symbol": {list, "WTICO/USD", "", map[string]any{"watchers": "WTICO/USD|M5,WTICO/USD|H1"}, nil},
		"a cleared list":             {list, "WTICO/USD", "M5", map[string]any{"watchers": ""}, []string{"WTICO/USD|M5"}},
		"an added pair":              {list, "WTICO/USD", "M5", map[string]any{"watchers": "BTC/USD|M5,XAU/USD|H1,WTICO/USD|H1,WTICO/USD"}, nil},
		"an unrelated edit":          {list, "WTICO/USD", "M5", map[string]any{"port": float64(9000)}, nil},
		"a pair already unwatched":   {list, "NAS100/USD", "M5", map[string]any{"watchers": "WTICO/USD|M5"}, nil},
		"unused default pair":        {list, "WTICO/USD", "M5", map[string]any{"instrument": "BTC/USD"}, nil},
		"default instrument":         {fallback, "XAU/USD", "H1", map[string]any{"instrument": "BCO/USD"}, []string{"XAU/USD|H1"}},
		"default timeframe":          {fallback, "XAU/USD", "H1", map[string]any{"granularity": "M5"}, []string{"XAU/USD|H1"}},
		"a list without the default": {fallback, "XAU/USD", "H1", map[string]any{"watchers": "WTICO/USD|M5"}, []string{"XAU/USD|H1"}},
		"a list with the default":    {fallback, "XAU/USD", "H1", map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1"}, nil},
		"default behind a list without an instrument": {map[string]any{"watchers": "|M5", "instrument": "XAU/USD", "granularity": "H1"}, "XAU/USD", "H1",
			map[string]any{"watchers": "WTICO/USD|M5"}, []string{"XAU/USD|H1"}},
		"an entry of three parts": {map[string]any{"watchers": "WTICO/USD|M5|x,XAU/USD|H1"}, "WTICO/USD", "M5",
			map[string]any{"watchers": "XAU/USD|H1"}, []string{"WTICO/USD|M5"}},
		"a muted pair": {map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|H1", "mutedPairs": "WTICO/USD|M5"}, "WTICO/USD", "M5",
			map[string]any{"watchers": "XAU/USD|H1", "mutedPairs": nil}, []string{"WTICO/USD|M5"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			if _, _, err := settings.Write(ctx, d, settings.FromAPI, tc.seed, nil); err != nil {
				t.Fatal(err)
			}
			id := openPosition(t, d, "open", tc.instrument, tc.gran)
			before := load(t, d)
			_, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil)
			if len(tc.held) == 0 {
				if err != nil {
					t.Fatalf("got %v, want the write stored", err)
				}
				return
			}
			var held settings.PositionError
			if !errors.As(err, &held) || !slices.Equal(held.Pairs, tc.held) {
				t.Fatalf("got %v, want %v held", err, tc.held)
			}
			if after := load(t, d); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
			}
			if err := ledger.Close(ctx, d, "close", id, 101, "manual", time.Date(2026, 1, 5, 11, 0, 0, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil); err != nil {
				t.Fatalf("a closed position still holds its pair: %v", err)
			}
		})
	}
}

func TestAnOpenPositionIsReportedBeforeItsEnabledBot(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	seed := map[string]any{
		"watchers": "WTICO/USD|M5,XAU/USD|H1",
		"bot":      map[string]any{"bots": map[string]any{"WTICO/USD|M5": map[string]any{"enabled": true}}},
	}
	if _, _, err := settings.Write(ctx, d, settings.FromAPI, seed, nil); err != nil {
		t.Fatal(err)
	}
	openPosition(t, d, "open", "WTICO/USD", "M5")
	before := load(t, d)
	_, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"watchers": "XAU/USD|H1"}, nil)
	var held settings.PositionError
	if !errors.As(err, &held) || !slices.Equal(held.Pairs, []string{"WTICO/USD|M5"}) {
		t.Fatalf("got %v, want the position error", err)
	}
	if after := load(t, d); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
	}
}

func TestAnUnreadableLedgerRefusesOnlyARemoval(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	write := func(watchers string) error {
		_, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"watchers": watchers}, nil)
		return err
	}
	if err := write("WTICO/USD|M5,XAU/USD|H1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("ALTER TABLE ledger_positions RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	if err := write("WTICO/USD|M5"); err == nil || load(t, d).Revision != 1 {
		t.Fatalf("a failed position check allowed the removal: %v", err)
	}
	if err := write("WTICO/USD|M5,XAU/USD|H1,BTC/USD|M5"); err != nil {
		t.Fatalf("an addition needs no position check: %v", err)
	}
}

func TestAnInstrumentInUseCannotBeHidden(t *testing.T) {
	const (
		gold   = "XAU/USD"
		wait   = "Wait until its stop or target closes it."
		botOff = "Switch the bot off, then stop watching the pair."
		rule   = `INSERT INTO alert_rules (version,instrument,timeframe,conditions,cooldown_bars,mode,muted,evaluated_to,expires_at)
			VALUES (1,'XAU/USD','M15','[]',5,'once',1,'2026-01-01T00:00:00.000000Z',`
		agent = `INSERT INTO agents (id,name,instrument,granularity,allowed_tools,runtime,enabled) VALUES ('a','Trend','XAU/USD','H1','[]',`
	)
	watch := func(pairs string) map[string]any { return map[string]any{"watchers": "WTICO/USD|M5," + pairs} }
	bot := func(pairs string, block map[string]any) map[string]any {
		vals := watch(pairs)
		vals["bot"] = block
		return vals
	}
	one := func(on bool) map[string]any {
		return map[string]any{"bots": map[string]any{"XAU/USD|M5": map[string]any{"enabled": on}}}
	}
	paper := func(gran string) func(*testing.T, *sql.DB) {
		return func(t *testing.T, d *sql.DB) { openPosition(t, d, "open", gold, gran) }
	}
	stmt := func(stmts ...string) func(*testing.T, *sql.DB) {
		return func(t *testing.T, d *sql.DB) {
			for _, s := range stmts {
				if _, err := d.Exec(s); err != nil {
					t.Fatal(err, s)
				}
			}
		}
	}
	position := []string{agent + `'llm',0)`, `INSERT INTO sessions (agent_id) VALUES ('a')`,
		`INSERT INTO snapshots (idem_key,instrument,granularity,event,source,payload,digest) VALUES ('s','XAU/USD','H1','flip','engine','{}','d')`,
		`INSERT INTO runs (agent_id,session_id,snapshot_id,trigger) VALUES ('a',(SELECT id FROM sessions),1,'flip')`,
		`INSERT INTO shadow_positions (agent_id,run_id,instrument,granularity,side,notional,entry_price,entry_time,initial_stop,stop)
			VALUES ('a',1,'XAU/USD','H1','long',100,1.5,'2026-01-01T09:00:00.000000Z',1,1)`}
	for name, tc := range map[string]struct {
		seed map[string]any
		add  func(*testing.T, *sql.DB)
		want [][2]string // empty means that the instrument can be hidden
	}{
		"a paper position":                     {watch(""), paper("M5"), [][2]string{{"Open paper position M5", wait}}},
		"a paper position without a timeframe": {watch(""), paper(""), [][2]string{{"Open paper position", wait}}},
		"an agent position":                    {watch(""), stmt(position...), [][2]string{{"Open agent position H1", wait}}},
		"a closed agent position":              {watch(""), stmt(append(slices.Clone(position), `UPDATE shadow_positions SET status='closed'`)...), nil},
		"a bot":                                {bot("XAU/USD|M5", one(true)), nil, [][2]string{{"Paper bot M5", botOff}, {"Watched pair M5", "Stop watching the pair."}}},
		"a bot that is off":                    {bot("", one(false)), nil, nil},
		"a flat bot of every watched pair":     {bot("XAU/USD|H1", map[string]any{"enabled": true}), nil, [][2]string{{"Paper bot H1", botOff}, {"Watched pair H1", "Stop watching the pair."}}},
		"a flat bot that names the pair":       {bot("", map[string]any{"enabled": true, "watchers": "XAU/USD|H1"}), nil, [][2]string{{"Paper bot H1", botOff}}},
		"a flat bot that is off":               {bot("", map[string]any{"enabled": false, "watchers": "XAU/USD|H1"}), nil, nil},
		"two watched pairs":                    {watch("XAU/USD|M5,XAU/USD|H1"), nil, [][2]string{{"Watched pair H1", "Stop watching the pair."}, {"Watched pair M5", "Stop watching the pair."}}},
		"the default pair":                     {map[string]any{"instrument": gold, "granularity": "H1"}, nil, [][2]string{{"Default pair H1", "Watch another pair first."}}},
		"a default pair that is not used":      {map[string]any{"instrument": gold, "watchers": "WTICO/USD|M5"}, nil, nil},
		"a muted alert rule":                   {watch(""), stmt(rule + `'2099-01-01T00:00:00.000000Z')`), [][2]string{{"Alert rule M15", "Delete the rule or wait until it expires."}}},
		"an expired alert rule":                {watch(""), stmt(rule + `'2026-01-01T00:00:00.000000Z')`), nil},
		"an agent":                             {watch(""), stmt(agent + `'llm',1)`), [][2]string{{"Agent Trend", "Switch the agent off."}}},
		"an agent that is off":                 {watch(""), stmt(agent + `'llm',0)`), nil},
		"a mock agent, which no page shows":    {watch(""), stmt(agent + `'mock',1)`), nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, d := t.Context(), testutil.DB(t)
			testutil.StoreSettings(t, d, tc.seed)
			if tc.add != nil {
				tc.add(t, d)
			}
			var holding []settings.Use // what also forbids to switch OANDA off
			for _, u := range tc.want {
				if u[1] == wait {
					holding = append(holding, settings.Use{Symbol: gold, Use: u[0], Recovery: wait})
				} else if u[1] == botOff {
					holding = append(holding, settings.Use{Symbol: gold, Use: u[0], Recovery: "Switch the bot off."})
				}
			}
			var held settings.UseError
			_, _, offErr := settings.Write(ctx, d, settings.FromAPI, map[string]any{"oandaOff": true}, nil)
			refused := errors.As(offErr, &held)
			ofGold := slices.DeleteFunc(slices.Clone(held.Uses), func(u settings.Use) bool { return u.Symbol != gold }) // a flat bot also trades WTI
			if refused != (len(holding) > 0) || !refused && offErr != nil || !slices.Equal(ofGold, holding) || settings.Off(load(t, d).Values) == refused {
				t.Fatalf("switched off: %v, want %v", offErr, holding)
			}
			before := load(t, d)
			_, _, err := settings.Write(ctx, d, settings.FromAPI, map[string]any{"port": float64(9000), "oandaHidden": []any{gold}}, nil)
			if len(tc.want) == 0 {
				if hidden, herr := settings.Hidden(ctx, d, load(t, d).Values); err != nil || herr != nil || !slices.Equal(hidden, []string{gold}) {
					t.Fatalf("hidden %v, %v, %v", hidden, err, herr)
				}
				return
			}
			var want []settings.Use
			for _, u := range tc.want {
				want = append(want, settings.Use{Symbol: gold, Use: u[0], Recovery: u[1]})
			}
			var used settings.UseError
			if !errors.As(err, &used) || !slices.Equal(used.Uses, want) || !strings.Contains(err.Error(), tc.want[0][0]+": "+tc.want[0][1]) {
				t.Fatalf("got %v, want %v", err, want)
			}
			if after := load(t, d); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused write changed the store: %+v, was %+v", after, before)
			}
		})
	}
}

func TestWhileOandaIsOffNoBotIsSwitchedOn(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	bots := func(gold, silver bool) map[string]any {
		return map[string]any{"bots": map[string]any{"XAU/USD|M5": map[string]any{"enabled": gold}, "XAG/USD|M5": map[string]any{"enabled": silver}}}
	}
	// only a direct change of the store gives two bots that are on while OANDA is off
	testutil.StoreSettings(t, d, map[string]any{"watchers": "XAU/USD|M5,XAG/USD|M5", "bot": bots(true, true), "oandaOff": true})
	for _, tc := range []struct {
		name    string
		patch   map[string]any
		refused string // the symbol of the bot that is refused
	}{
		{"another setting", map[string]any{"port": float64(9000)}, ""},
		{"one of two bots is switched off", map[string]any{"bot": bots(true, false)}, ""},
		{"it is switched on again", map[string]any{"bot": bots(true, true)}, "XAG/USD"},
		{"the last bot is switched off", map[string]any{"bot": bots(false, false)}, ""},
		{"a flat bot is switched on", map[string]any{"bot": map[string]any{"enabled": true, "watchers": "XAU/USD|M5"}}, "XAU/USD"},
		{"OANDA and a bot are switched on in one write", map[string]any{"bot": bots(true, false), "oandaOff": false}, ""},
		{"OANDA is switched off with a bot on", map[string]any{"oandaOff": true}, "XAU/USD"},
		{"OANDA and the bot are switched off in one write", map[string]any{"bot": bots(false, false), "oandaOff": true}, ""},
	} {
		before := load(t, d)
		_, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil)
		if tc.refused == "" {
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			continue
		}
		recovery := "Switch OANDA on first."
		if !settings.Off(before.Values) {
			recovery = "Switch the bot off."
		}
		var used settings.UseError
		if want := []settings.Use{{Symbol: tc.refused, Use: "Paper bot M5", Recovery: recovery}}; !errors.As(err, &used) || !slices.Equal(used.Uses, want) ||
			!strings.Contains(err.Error(), recovery) || !reflect.DeepEqual(load(t, d), before) {
			t.Fatalf("%s: %v, want %v and an unchanged store", tc.name, err, want)
		}
	}
}

func TestOnlyANewlyHiddenInstrumentIsRefused(t *testing.T) {
	ctx, d := t.Context(), testutil.DB(t)
	bots := func(h1 bool) map[string]any {
		return map[string]any{"bots": map[string]any{"XAU/USD|M5": map[string]any{"enabled": true}, "XAU/USD|H1": map[string]any{"enabled": h1}}}
	}
	testutil.StoreSettings(t, d, map[string]any{"watchers": "WTICO/USD|M5,XAU/USD|M5,XAU/USD|H1", "bot": bots(true), "oandaHidden": []any{"XAU/USD"}})
	for _, tc := range []struct {
		name    string
		patch   map[string]any
		refused bool
		hidden  []string // after the write
	}{
		{"one of two bots is switched off", map[string]any{"bot": bots(false)}, false, nil},
		{"another instrument is hidden", map[string]any{"oandaHidden": []any{"XAU/USD", "BTC/USD"}}, false, []string{"BTC/USD"}},
		{"another instrument in use is hidden", map[string]any{"oandaHidden": []any{"XAU/USD", "WTICO/USD"}}, true, []string{"BTC/USD"}},
		{"an instrument is hidden and watched in one write", map[string]any{"oandaHidden": []any{"EUR/USD"}, "watchers": "EUR/USD|M5,XAU/USD|M5,XAU/USD|H1"}, true, []string{"BTC/USD"}},
		{"the last use ends", map[string]any{"bot": nil, "watchers": "WTICO/USD|M5"}, false, []string{"XAU/USD", "BTC/USD"}},
		{"an instrument loses its use in the same write", map[string]any{"watchers": "EUR/USD|M5", "oandaHidden": []any{"WTICO/USD"}}, false, []string{"WTICO/USD"}},
		{"all are shown", map[string]any{"oandaHidden": []any{}}, false, nil},
	} {
		_, _, err := settings.Write(ctx, d, settings.FromAPI, tc.patch, nil)
		if used := (settings.UseError{}); errors.As(err, &used) != tc.refused || !tc.refused && err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if hidden, err := settings.Hidden(ctx, d, load(t, d).Values); err != nil || !slices.Equal(hidden, tc.hidden) {
			t.Fatalf("%s: hidden %v, want %v, %v", tc.name, hidden, tc.hidden, err)
		}
	}
}

// Without a store, each query would panic.
func TestWithoutAUsableHiddenListNothingIsHiddenAndNothingIsRead(t *testing.T) {
	for _, stored := range []any{nil, "XAU/USD", true, map[string]any{"XAU/USD": true}, []any{}, []any{"XAU/USD", float64(5)}, []any{"ALP/SPY"}} {
		if hidden, err := settings.Hidden(t.Context(), nil, map[string]any{"oandaHidden": stored}); err != nil || len(hidden) > 0 {
			t.Errorf("%v: hidden %v, %v", stored, hidden, err)
		}
	}
}

func TestSameBaseConcurrentWritesGiveOneSuccess(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	snap, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(8787)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := snap.Revision
	errs := make(chan error, 2)
	for _, port := range []float64{9001, 9002} {
		go func() {
			_, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": port}, &base)
			errs <- err
		}()
	}
	var ok, stale int
	for range 2 {
		var se settings.StaleError
		switch err := <-errs; {
		case err == nil:
			ok++
		case errors.As(err, &se) && se.Current == base+1:
			stale++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || stale != 1 || load(t, pool).Revision != base+1 {
		t.Fatalf("ok=%d stale=%d", ok, stale)
	}
}

// Load reads the revision and the values in one statement, so a load during a write never pairs an old
// revision with new values.
func TestLoadNeverPairsAnOldRevisionWithNewValues(t *testing.T) {
	pool := testutil.DB(t)
	ctx := context.Background()
	done := make(chan struct{})
	errs := make(chan error, 1)
	go func() {
		defer close(done)
		for n := 1; n <= 50; n++ {
			snap, _, err := settings.Write(ctx, pool, settings.FromAPI, map[string]any{"port": float64(1000 + n)}, nil)
			if err == nil && snap.Revision != int64(n) {
				err = errors.New("a write did not add exactly one revision")
			}
			if err != nil {
				errs <- err
				return
			}
		}
	}()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var loads int
	var bad []string
	mid := map[int64]bool{} // revisions seen while the writer still ran, so the test proves loads overlapped writes
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				snap, err := settings.Load(ctx, pool)
				mu.Lock()
				loads++
				port, _ := snap.Values["port"].(float64)
				if err != nil {
					bad = append(bad, err.Error())
				} else if snap.Revision > 0 && port != float64(1000+snap.Revision) {
					bad = append(bad, string(mustJSON(snap)))
				} else if snap.Revision > 0 && snap.Revision < 50 {
					mid[snap.Revision] = true
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	if len(bad) > 0 {
		t.Fatalf("%d of %d loads were inconsistent, first: %s", len(bad), loads, bad[0])
	}
	if len(mid) < 2 {
		t.Fatalf("only %d of %d loads overlapped the writes", len(mid), loads)
	}
	if snap := load(t, pool); snap.Revision != 50 || snap.Values["port"] != float64(1050) {
		t.Fatalf("final state: %+v", snap)
	}
}
