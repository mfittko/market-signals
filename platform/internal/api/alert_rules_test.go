package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/tools"
)

var ruleStart = time.Date(2026, 1, 5, 10, 6, 0, 0, time.UTC)

const (
	closeBelow = `{"kind":"close_beyond","dir":"below","level":91.69}`
	ruleDay    = 24 * time.Hour
)

type ruleAPI struct {
	t   *testing.T
	url string
	db  *sql.DB
	now time.Time
}

func newRuleAPI(t *testing.T) *ruleAPI {
	hs, st := setup(t)
	a := &ruleAPI{t: t, url: hs.URL + "/api/v1/alert-rules", db: st.DB, now: ruleStart}
	old := ruleNow
	ruleNow = func() time.Time { return a.now }
	t.Cleanup(func() { ruleNow = old })
	return a
}

// body is a valid rule for instrument that expires after ahead; extra adds scalar fields or repeats one, and the last one wins.
func (a *ruleAPI) body(instrument string, ahead time.Duration, extra string) string {
	return fmt.Sprintf(`{"version":1,"instrument":%q,"timeframe":"M5","conditions":[%s],"expiresAt":%q%s}`,
		instrument, closeBelow, a.now.Add(ahead).Format(time.RFC3339Nano), extra)
}

func (a *ruleAPI) send(method, suffix, body string, want int) map[string]any {
	a.t.Helper()
	code, out := call(a.t, method, a.url+suffix, "", body, nil)
	if code != want {
		a.t.Fatalf("%s %s %s: got %d %v, want %d", method, suffix, body, code, out, want)
	}
	return out
}

func (a *ruleAPI) create(body string) string {
	a.t.Helper()
	return fmt.Sprintf("/%v", a.send("POST", "", body, 200)["id"])
}

func (a *ruleAPI) list() []map[string]any {
	a.t.Helper()
	out := []map[string]any{}
	for _, r := range a.send("GET", "", "", 200)["rules"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func (a *ruleAPI) rows() string {
	a.t.Helper()
	var s string
	if err := a.db.QueryRow(`SELECT json_group_array(json_array(id, version, instrument, timeframe, conditions, cooldown_bars,
		mode, CAST(expires_at AS TEXT), muted, CAST(evaluated_to AS TEXT), reason)) FROM alert_rules`).Scan(&s); err != nil {
		a.t.Fatal(err)
	}
	return s
}

func TestRuleWritesRefuseInvalidInput(t *testing.T) {
	a := newRuleAPI(t)
	id := a.create(a.body("WTICO/USD", ruleDay, ""))
	before := a.rows()
	a.now = a.now.Add(time.Minute) // a stored write would now change evaluated_to
	with := func(extra string) string { return a.body("WTICO/USD", ruleDay, extra) }
	condition := func(c string) string { return strings.Replace(with(""), closeBelow, c, 1) }
	type refusal struct{ body, field string }
	cases := []refusal{
		{condition(`{"kind":"close_beyond","dir":"below"}`), "conditions[0].level"},
		{condition(closeBelow + `,{"kind":"moon"}`), "conditions[1].kind"},
		{condition(""), "conditions"},
		{with(`,"side":"buy"`), "side"},
		{condition(`{"kind":"rsi","comparator":">=","treshold":70}`), "treshold"},
		{strings.Replace(with(""), `"version":1,`, "", 1), "version"},
		{with(`,"expiresAt":""`), "expiresAt"},
		{with(`,"expiresAt":"tomorrow"`), "expiresAt"},
		{a.body("WTICO/USD", -time.Second, ""), "expiresAt"},
		{a.body("WTICO/USD", 0, ""), "expiresAt"},
		{a.body("WTICO/USD", 30*ruleDay+time.Second, ""), "expiresAt"},
		{with(`,"cooldownBars":-1`), "cooldownBars"},
		{with(`,"cooldownBars":10001`), "cooldownBars"},
		{with(`,"mode":"always"`), "mode"},
		{with("") + `{}`, "after the object"},
		{`[]`, "invalid JSON body"},
	}
	for _, c := range []string{
		`{"kind":"rsi","comparator":">="}`, `{"kind":"volume_ratio"}`, `{"kind":"volume_ratio","threshold":null}`,
		`{"kind":"vwap_distance","comparator":">="}`, `{"kind":"extreme_distance","reference":"high"}`,
		`{"kind":"atr_distance","reference":"vwap","comparator":"<="}`,
	} {
		cases = append(cases, refusal{condition(c), "conditions[0].threshold"})
	}
	// a repeated key must not lend its values to the conditions that replace them
	for _, key := range []string{"conditions", "Conditions"} {
		cases = append(cases, refusal{strings.Replace(condition(`{"kind":"volume_ratio","threshold":1.5}`), `"expiresAt"`,
			`"`+key+`":[{"kind":"volume_ratio"}],"expiresAt"`, 1), "conditions[0].threshold"})
	}
	cases = append(cases,
		refusal{condition(`{"kind":"volume_ratio","threshold":1.5,"threshold":null}`), "conditions[0].threshold"},
		refusal{condition(`{"kind":"volume_ratio","threshold":"1.5"}`), "conditions: "},
		refusal{strings.Replace(with(""), `"conditions":[`+closeBelow+`],`, "", 1), "conditions: "})
	refuse := func(method, suffix string, c refusal) {
		t.Helper()
		out := a.send(method, suffix, c.body, 400)
		if msg, _ := out["error"].(string); !strings.Contains(msg, c.field) {
			t.Errorf("%s %s: error %q does not name %s", method, c.body, msg, c.field)
		}
		if got := a.rows(); got != before {
			t.Fatalf("%s %s changed the rows to %s", method, c.body, got)
		}
	}
	for _, c := range cases {
		refuse("POST", "", c)
		refuse("PUT", id, c)
	}
	refuse("PUT", id, refusal{a.body("EUR/USD", ruleDay, ""), "instrument"})
	refuse("PUT", id, refusal{with(`,"timeframe":"H1"`), "timeframe"})
	refuse("PUT", id, refusal{a.body("EUR/USD", ruleDay, ""), "create a new rule"})
	refuse("PATCH", id, refusal{`{}`, "muted"})
	refuse("PATCH", id, refusal{`{"muted":true,"mode":"once"}`, "mode"})
	for _, m := range []string{"PUT", "PATCH", "DELETE"} {
		refuse(m, "/x", refusal{with(""), "rule id"})
	}
	for method, body := range map[string]string{"PUT": with(""), "PATCH": `{"muted":true}`, "DELETE": ""} {
		a.send(method, "/999", body, 404)
	}
	if got := a.rows(); got != before {
		t.Fatalf("an unknown id changed the rows to %s", got)
	}
}

// A rule of an older store can still be listed, muted and deleted.
func TestARuleForAMarketWithoutBarsIsRefused(t *testing.T) {
	a := newRuleAPI(t)
	id := a.create(a.body("WTICO/USD", ruleDay, ""))
	if _, err := a.db.Exec(`UPDATE alert_rules SET instrument='ALP/SPY'`); err != nil {
		t.Fatal(err)
	}
	before := a.rows()
	a.now = a.now.Add(time.Minute) // a stored write would now change evaluated_to
	const want = "Alerts for this instrument are not available yet, because the program does not store its bars. Choose another instrument."
	for _, instrument := range []string{"ALP/SPY", "ALA/SPY"} {
		for method, suffix := range map[string]string{"POST": "", "PUT": id} {
			if out := a.send(method, suffix, a.body(instrument, ruleDay, ""), 400); out["error"] != want {
				t.Errorf("%s %s: %v", method, instrument, out)
			}
		}
	}
	if got := a.rows(); got != before {
		t.Errorf("a refused write changed the rows to %s", got)
	}
	a.send("PATCH", id, `{"muted":true}`, 200)
	if list := a.list(); len(list) != 1 || list[0]["instrument"] != "ALP/SPY" || list[0]["state"] != "muted" {
		t.Errorf("rules %v", list)
	}
	a.send("DELETE", id, "", 200)
	if list := a.list(); len(list) != 0 {
		t.Errorf("rules %v", list)
	}
}

func TestRuleBoundariesAndDefaultsAreStored(t *testing.T) {
	a := newRuleAPI(t)
	a.create(strings.Replace(a.body("WTICO/USD", 30*ruleDay, ""), closeBelow, `{"kind":"rsi","comparator":"<=","threshold":0}`, 1))
	a.create(a.body("WTICO/USD", ruleDay, `,"mode":"repeat"`))
	a.create(a.body("WTICO/USD", ruleDay, `,"mode":"repeat","cooldownBars":0`))
	a.create(a.body("WTICO/USD", ruleDay, `,"mode":"repeat","cooldownBars":10000`))
	list := a.list()
	for i, want := range []struct {
		mode     string
		cooldown float64
	}{{"once", 5}, {"repeat", 5}, {"repeat", 0}, {"repeat", 10000}} {
		if list[i]["mode"] != want.mode || list[i]["cooldownBars"] != want.cooldown {
			t.Errorf("rule %d: %v", i, list[i])
		}
	}
	if list[0]["expiresAt"] != "2026-02-04T10:06:00Z" {
		t.Errorf("expiry: %v", list[0]["expiresAt"])
	}
	// the list must keep a threshold of 0, or a client could not send the rule back
	if c := list[0]["conditions"].([]any)[0].(map[string]any); c["threshold"] != 0.0 {
		t.Errorf("condition: %v", c)
	}
}

func TestRuleExpiryWithAnOffsetIsListedInUTC(t *testing.T) {
	a := newRuleAPI(t)
	a.create(a.body("WTICO/USD", ruleDay, `,"expiresAt":"2026-01-06T12:06:00+02:00"`))
	if got := a.list()[0]["expiresAt"]; got != "2026-01-06T10:06:00Z" {
		t.Errorf("expiry: %v", got)
	}
}

func TestRuleStateFollowsTheClockAndTheMutedFlag(t *testing.T) {
	a := newRuleAPI(t)
	id := a.create(a.body("WTICO/USD", ruleDay, ""))
	state := func(want string) {
		t.Helper()
		if l := a.list(); len(l) != 1 || l[0]["state"] != want {
			t.Fatalf("want %s: %v", want, l)
		}
	}
	state("active")
	a.send("PATCH", id, `{"muted":true}`, 200)
	state("muted")
	a.send("PUT", id, a.body("WTICO/USD", ruleDay, `,"mode":"repeat"`), 200)
	state("muted")
	a.now = ruleStart.Add(ruleDay)
	state("expired")
	a.now = a.now.Add(-time.Microsecond)
	state("muted")
	a.send("PATCH", id, `{"muted":false}`, 200)
	state("active")
	a.now = ruleStart.Add(ruleDay)
	state("expired")
	a.send("PUT", id, a.body("WTICO/USD", ruleDay, ""), 200)
	state("active")
	a.send("DELETE", id, "", 200)
	if l := a.list(); len(l) != 0 {
		t.Fatalf("after delete: %v", l)
	}
}

func TestRuleListNamesAnUnwatchedPair(t *testing.T) {
	a := newRuleAPI(t)
	watch := func(pairs string) {
		t.Helper()
		if _, _, err := settings.Write(t.Context(), a.db, settings.FromAPI, map[string]any{"watchers": pairs}, nil); err != nil {
			t.Fatal(err)
		}
	}
	watch("WTICO/USD|M5,EUR/USD|H1")
	a.create(a.body("WTICO/USD", ruleDay, ""))
	a.create(a.body("EUR/USD", ruleDay, "")) // watched on H1 only
	reasons := func(want ...string) {
		t.Helper()
		for i, r := range a.list() {
			if r["reason"] != want[i] {
				t.Errorf("rule %d: reason %q, want %q", i, r["reason"], want[i])
			}
		}
	}
	reasons("", "pair not watched")
	watch("EUR/USD|M5")
	reasons("pair not watched", "")
}

func TestRuleLimits(t *testing.T) {
	for _, limit := range []struct {
		name  string
		count int
		pairs int
	}{{"at most 10 active rules for AAA0", 10, 1}, {"at most 50 active rules in total", 50, 6}} {
		t.Run(limit.name, func(t *testing.T) {
			a := newRuleAPI(t)
			// one muted and one expired rule for the instrument that the test fills up; neither counts
			muted := a.create(a.body("AAA0", ruleDay, ""))
			a.send("PATCH", muted, `{"muted":true}`, 200)
			expired := a.create(a.body("AAA0", time.Minute, ""))
			a.now = a.now.Add(time.Hour)
			var last string
			for i := range limit.count {
				last = a.create(a.body(fmt.Sprintf("AAA%d", i%limit.pairs), ruleDay, ""))
			}
			full := func() {
				t.Helper()
				before := a.rows()
				for _, w := range [][3]string{
					{"POST", "", a.body("AAA0", ruleDay, "")},
					{"PUT", expired, a.body("AAA0", ruleDay, "")},
					{"PATCH", muted, `{"muted":false}`},
				} {
					if msg := a.send(w[0], w[1], w[2], 409)["error"]; !strings.Contains(fmt.Sprint(msg), limit.name) {
						t.Errorf("%s: %v", w[0], msg)
					}
				}
				if a.rows() != before {
					t.Fatal("a refused write changed the rows")
				}
			}
			full()
			// an edit of an active rule and of a muted rule needs no new place
			lastPair := fmt.Sprintf("AAA%d", (limit.count-1)%limit.pairs)
			a.send("PUT", last, a.body(lastPair, 2*time.Hour, ""), 200)
			a.send("PUT", muted, a.body("AAA0", ruleDay, ""), 200)

			// muting frees one place, which each path can take
			a.send("PATCH", last, `{"muted":true}`, 200)
			a.send("PATCH", muted, `{"muted":false}`, 200)
			a.send("PATCH", muted, `{"muted":true}`, 200)
			a.send("PATCH", last, `{"muted":false}`, 200)
			full()
			// an expiry frees one place
			a.now = a.now.Add(2 * time.Hour)
			a.send("PUT", expired, a.body("AAA0", ruleDay, ""), 200)
			a.send("POST", "", a.body("AAA0", ruleDay, ""), 409)
		})
	}
}

func TestConcurrentRuleCreatesTakeOnePlace(t *testing.T) {
	a := newRuleAPI(t)
	for range 9 {
		a.create(a.body("WTICO/USD", ruleDay, ""))
	}
	body := a.body("WTICO/USD", ruleDay, "")
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			resp, err := http.Post(a.url, "application/json", strings.NewReader(body))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			codes[i] = resp.StatusCode
		})
	}
	wg.Wait()
	if codes[0]+codes[1] != 200+409 || len(a.list()) != 10 {
		t.Fatalf("codes %v, %d rules", codes, len(a.list()))
	}
}

func TestRuleRoutesRefuseForeignPages(t *testing.T) {
	a := newRuleAPI(t)
	id := a.create(a.body("WTICO/USD", ruleDay, ""))
	before := a.rows()
	a.now = a.now.Add(time.Minute)
	for _, w := range [][3]string{
		{"GET", "", ""}, {"POST", "", a.body("WTICO/USD", ruleDay, "")}, {"PUT", id, a.body("WTICO/USD", ruleDay, "")},
		{"PATCH", id, `{"muted":true}`}, {"DELETE", id, ""},
	} {
		req, _ := http.NewRequest(w[0], a.url+w[1], strings.NewReader(w[2]))
		req.Host = "evil.example"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Errorf("%s with a foreign Host: %d", w[0], resp.StatusCode)
		}
		if w[0] == "GET" {
			continue
		}
		if code, _ := call(t, w[0], a.url+w[1], "", w[2], map[string]string{"Origin": "https://evil.example"}); code != 403 {
			t.Errorf("%s with a foreign Origin: %d", w[0], code)
		}
	}
	if got := a.rows(); got != before {
		t.Fatalf("a refused request changed the rows to %s", got)
	}
}

func TestNoWorkerToolNamesARule(t *testing.T) {
	for _, d := range tools.Definitions() {
		if strings.Contains(strings.ToLower(d.Name), "rule") {
			t.Errorf("worker tool %s", d.Name)
		}
	}
}

func TestRuleRoutesReportAStoreFailure(t *testing.T) {
	a := newRuleAPI(t)
	a.db.Close()
	a.send("GET", "", "", 500)
	a.send("POST", "", a.body("WTICO/USD", ruleDay, ""), 500)
}
