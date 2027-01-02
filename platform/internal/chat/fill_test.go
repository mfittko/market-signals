package chat

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mfittko/market-signals/platform/internal/runtime"
)

func TestFillFormFieldsOfTheMap(t *testing.T) {
	raw := string(pagesJSON)
	for _, setting := range []string{"filterMaxCompletionTokens", "Filter completion token limit", "NEWSAPI_AI_MODE", "NewsAPI.ai mode", "GNEWS_MODE", "GNews mode"} {
		if strings.Contains(raw, setting) {
			t.Errorf("the map must not hold %s", setting)
		}
	}
	for _, p := range Pages {
		names := slices.Clone(p.Filters)
		for _, name := range names { // the function choices reads the values of these three
			if p.Values[name] == nil && !slices.Contains([]string{"desk Market", "runs Instrument", "evaluation Instrument and timeframe"}, p.Name+" "+name) {
				t.Errorf("%s: %s has no values", p.Name, name)
			}
		}
		for _, f := range p.Forms {
			names = append(names, f.Fields...)
			for _, field := range f.Fields { // no form field needs the database, and a field without a check would refuse each value
				if p.Values[field] == nil && numberFields[field] == "" && field != "Strategy prompt" {
					t.Errorf("%s has no check of its value", field)
				}
			}
		}
		for name, values := range p.Values {
			if !slices.Contains(names, name) || len(values) < 2 {
				t.Errorf("%s: %s has the values %v", p.Name, name, values)
			}
		}
	}
	if def := fillDef(Pages); len(def.Description) > 1024 {
		t.Errorf("the description has %d bytes", len(def.Description))
	}
}

const noStrategy = "form: Strategy text belongs to one item of the page strategies, and you saw none open. Open the item by its name first with open_page"

func TestFillFormAfterOpenPageWithoutAnID(t *testing.T) {
	var fills []string
	g := &ToolGateway{Pages: Pages, At: "strategies", ID: "Trend", Fill: func(_ context.Context, label string, _ []FieldValue) error {
		fills = append(fills, label)
		return nil
	}, Open: func(context.Context, Page, string) (json.RawMessage, Thread, error) { return nil, Thread{}, nil }}
	if _, err := g.openPage(t.Context(), map[string]any{"page": "strategies"}); err != nil {
		t.Fatal(err)
	}
	args := func(form, field, value string) map[string]any {
		return map[string]any{"form": form, "fields": []any{map[string]any{"field": field, "value": value}}}
	}
	if _, err := g.fillForm(t.Context(), args("Strategy text", "Strategy prompt", "Buy.")); err == nil || !strings.HasPrefix(err.Error(), noStrategy) || fills != nil {
		t.Errorf("filled in %q, err %v", fills, err)
	}
	if _, err := g.fillForm(t.Context(), args(filtersForm, "Filter strategies", "All")); err != nil || len(fills) != 1 {
		t.Errorf("filled in %q, err %v", fills, err)
	}
}

// A fill is no change, so one answer can fill in fields before and after its one change.
func TestModelStepsSwitchAndFill(t *testing.T) {
	const args, done = `{"action":"switch_alert_rule","rule":3,"on":false}`, `{"changed":"rule 3"}`
	var events, results []string
	g := &ToolGateway{Pages: Pages, At: "alerts", Run: func(context.Context, string, map[string]any) (json.RawMessage, error) {
		events = append(events, "switch")
		return json.RawMessage(done), nil
	}, Fill: func(_ context.Context, label string, _ []FieldValue) error {
		events = append(events, label)
		return nil
	}}
	kind := func(value string) string {
		return `{"form":"filters","fields":[{"field":"Kind","value":"` + value + `"}]}`
	}
	model := scriptedModel(t, func(_ context.Context, req chatRequest) (map[string]any, any) {
		for _, m := range req.Messages {
			if m["role"] == "tool" {
				results = append(results, m["content"].(string))
			}
		}
		if results != nil {
			return map[string]any{"role": "assistant", "content": "Done"}, "stop"
		}
		return map[string]any{"role": "assistant", "tool_calls": []any{toolRequest("a", fillForm, kind("Signals")), toolRequest("b", runAction, args), toolRequest("c", fillForm, kind("Alert rules"))}}, "tool_calls"
	})
	for step := range ModelSteps(model, g, "", "") {
		for _, err := range step(t.Context()) {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if want := []string{"Kind: Signals", "switch", "Kind: Alert rules"}; !slices.Equal(events, want) {
		t.Errorf("events %q, want %q", events, want)
	}
	if len(results) != 3 || !strings.Contains(results[0], "Sent to the console") || results[1] != toolOutput(done) || !strings.Contains(results[2], "Sent to the console") {
		t.Errorf("results %q", results)
	}
}

// Each script holds the arguments of the fill_form calls of one answer, one call for each model step.
func TestModelStepsFillForm(t *testing.T) {
	const good, sent = `{"form":"Strategy text","fields":[{"field":"Strategy prompt","value":"Buy."}]}`, `Strategy text [{"field":"Strategy prompt","value":"Buy."}]`
	const valuesForm, forms = `{"form":"Signal values","fields":[`, "form: unknown, expected one of: filters, Strategy text, Signal values"
	const numbers = "field: unknown, expected one of: Fresh flip window, Impulse volume multiple"
	long := strings.Repeat("x", MaxStrategyText)
	text := func(value string) string {
		return `{"form":"Strategy text","fields":[{"field":"Strategy prompt","value":` + value + `}]}`
	}
	for name, tc := range map[string]struct {
		at    string // the page that the copilot sees and its id
		args  string
		fills string // the sent label and fields, empty for a refusal
		want  string // the start of a refusal
	}{
		"strategy text":            {"strategies Trend", good, sent, ""},
		"no open strategy":         {"strategies", good, "", noStrategy},
		"filter, no open strategy": {"strategies", `{"form":"filters","fields":[{"field":"Filter strategies","value":"All"}]}`, `Filter strategies: All [{"field":"Filter strategies","value":"All"}]`, ""},
		"longest text":             {"strategies Trend", text(`"` + long + `"`), `Strategy text [{"field":"Strategy prompt","value":"` + long + `"}]`, ""},
		"text above the limit":     {"strategies Trend", text(`"` + long + `x"`), "", "Strategy prompt: expected a text of 1 to 32768 bytes"},
		"blank text":               {"strategies Trend", text(`" "`), "", "Strategy prompt: expected a text"},
		"list as text":             {"strategies Trend", text(`["Buy."]`), "", "Strategy prompt: expected a text"},
		"numbers":                  {"alerts", valuesForm + `{"field":"Fresh flip window","value":3},{"field":"Impulse volume multiple","value":" 2.50 "},{"field":"Impulse cooldown","value":""}]}`, `Signal values [{"field":"Fresh flip window","value":"3"},{"field":"Impulse volume multiple","value":"2.5"},{"field":"Impulse cooldown","value":""}]`, ""},
		"numbers on another page":  {"settings", valuesForm + `{"field":"Fresh flip window","value":3}]}`, "", "form: Signal values is on the page alerts. Open it first with open_page"},
		"tick box":                 {"alerts", `{"form":"filters","fields":[{"field":"hide filtered-out signals","value":false}]}`, `hide filtered-out signals: off [{"field":"hide filtered-out signals","value":"off"}]`, ""},
		"number that is refused":   {"alerts", valuesForm + `{"field":"Impulse volume multiple","value":"0.5"}]}`, "", "Impulse volume multiple: impulseVolMult: must be a number >= 1"},
		"part of a bar":            {"alerts", valuesForm + `{"field":"Fresh flip window","value":1.5}]}`, "", "Fresh flip window: freshBars: must be an integer from 0"},
		"word as number":           {"alerts", valuesForm + `{"field":"Fresh flip window","value":"three"}]}`, "", "Fresh flip window: expected a number"},
		"exponent":                 {"alerts", valuesForm + `{"field":"Fresh flip window","value":"1e2"}]}`, "", "Fresh flip window: expected a number"},
		"list as number":           {"alerts", valuesForm + `{"field":"Fresh flip window","value":[]}]}`, "", "Fresh flip window: expected a number"},
		"one wrong field of two":   {"alerts", valuesForm + `{"field":"Fresh flip window","value":3},{"field":"Impulse cooldown","value":-1}]}`, "", "Impulse cooldown: expected a number"},
		"field twice":              {"alerts", valuesForm + `{"field":"Fresh flip window","value":3},{"field":"Fresh flip window","value":4}]}`, "", "fields: expected each field once"},
		"part more in a field":     {"alerts", valuesForm + `{"field":"Fresh flip window","value":3,"save":true}]}`, "", "fields: expected each field once"},
		"wrong value key":          {"alerts", valuesForm + `{"field":"Fresh flip window","val":5}]}`, "", "fields: expected each field once"},
		"null as value":            {"alerts", valuesForm + `{"field":"Fresh flip window","value":null}]}`, "", "fields: expected each field once"},
		"paid field":               {"alerts", valuesForm + `{"field":"filterMaxCompletionTokens","value":9}]}`, "", numbers},
		"key field":                {"alerts", valuesForm + `{"field":"Pushover user key","value":"x"}]}`, "", numbers},
		"filters":                  {"alerts", `{"form":"filters","fields":[{"field":"Kind","value":"Alert rules"},{"field":"hide filtered-out signals","value":"off"}]}`, `Kind: Alert rules, hide filtered-out signals: off [{"field":"Kind","value":"Alert rules"},{"field":"hide filtered-out signals","value":"off"}]`, ""},
		"unknown value":            {"alerts", `{"form":"filters","fields":[{"field":"Kind","value":"rule"}]}`, "", "Kind: unknown value, expected one of: All, Signals, Agent proposals"},
		"address as value":         {"settings", `{"form":"filters","fields":[{"field":"Tab","value":"https://example.com/"}]}`, "", "Tab: unknown value, expected one of: Models, Providers, Notifications, Theme"},
		"filter of another page":   {"alerts", `{"form":"filters","fields":[{"field":"Filter strategies","value":"All"}]}`, "", "field: Filter strategies is on the page strategies. Open it first with open_page"},
		"unknown filter":           {"alerts", `{"form":"filters","fields":[{"field":"Side","value":"buy"}]}`, "", "field: unknown, expected one of: Kind, hide filtered-out signals"},
		"page without filters":     {"portfolio", `{"form":"filters","fields":[{"field":"Side","value":"buy"}]}`, "", "form: this page has no filters. The system text lists the pages with filters."},
		"form of another page":     {"runs", good, "", "form: Strategy text is on the page strategies. Open it first with open_page"},
		"unknown form":             {"strategies", `{"form":"Orders","fields":[{"field":"Side","value":"buy"}]}`, "", forms},
		"address as form":          {"strategies", `{"form":"/strategies","fields":[]}`, "", forms},
		"number as form":           {"strategies", `{"form":7}`, "", forms},
		"no arguments":             {"strategies", `{}`, "", forms},
		"no fields":                {"strategies Trend", `{"form":"Strategy text"}`, "", "fields: expected a list of objects with field and value, field is one of: Strategy prompt"},
		"text as fields":           {"strategies Trend", `{"form":"Strategy text","fields":"Buy."}`, "", "fields: expected a list"},
		"text as field":            {"strategies Trend", `{"form":"Strategy text","fields":["Buy."]}`, "", "field: unknown, expected one of: Strategy prompt"},
		"unknown argument":         {"strategies", `{"form":"Strategy text","fields":[],"address":"/settings"}`, "", "unknown argument, expected form and fields"},
		"filter from the database": {"desk", `{"form":"filters","fields":[{"field":"Market","value":"all"}]}`, "", "tool unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			var fills, results []string
			at, id, _ := strings.Cut(tc.at, " ")
			g := &ToolGateway{Pages: Pages, At: at, ID: id, Fill: func(_ context.Context, label string, fields []FieldValue) error {
				raw, _ := json.Marshal(fields)
				fills = append(fills, label+" "+string(raw))
				return nil
			}, Open: func(context.Context, Page, string) (json.RawMessage, Thread, error) {
				return json.RawMessage(`{}`), Thread{}, nil
			}}
			// after the tested call, the same answer opens the form and fills it in
			script := []toolCall{{name: fillForm, args: json.RawMessage(tc.args)}, {name: openPage, args: json.RawMessage(`{"page":"strategies","id":"Trend"}`)}, {name: fillForm, args: json.RawMessage(good)}}
			calls := 0
			model := scriptedModel(t, func(_ context.Context, req chatRequest) (map[string]any, any) {
				if last := req.Messages[len(req.Messages)-1]; last["role"] == "tool" {
					results = append(results, last["content"].(string))
				}
				if calls++; calls > len(script) {
					return map[string]any{"role": "assistant", "content": "Done"}, "stop"
				}
				c := script[calls-1]
				return map[string]any{"role": "assistant", "tool_calls": []any{toolRequest("1", c.name, string(c.args))}}, "tool_calls"
			})
			var err error
			for step := range ModelSteps(model, g, "", "") {
				for _, e := range step(t.Context()) {
					err = errors.Join(err, e)
				}
			}
			want := []string{sent}
			if tc.fills != "" {
				want = []string{tc.fills, sent}
			}
			if err != nil || len(results) != 3 || !slices.Equal(fills, want) {
				t.Fatalf("filled in %.300q, want %.300q, results %.500q, err %v", fills, want, results, err)
			}
			if tc.fills == "" {
				if !strings.HasPrefix(results[0], strings.TrimSuffix(toolOutput(tc.want), "\n"+runtime.UntrustedClose)) {
					t.Errorf("refusal %s, want %s", results[0], tc.want)
				}
			} else if !strings.Contains(results[0], "Nothing is saved") {
				t.Errorf("result %s", results[0])
			}
		})
	}
}
