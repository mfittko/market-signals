package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/news"
)

func TestArticleLimits(t *testing.T) {
	for _, tc := range []struct {
		hours, items         any
		wantHours, wantItems int
	}{
		{1, 1, 1, 1}, {72.0, 20.0, 72, 20}, {48.0, 9, 48, 9},
		{nil, nil, 12, 20}, {0, 0, 12, 20}, {-1, -1, 12, 20},
		{73, 2, 12, 2}, {21, 21, 21, 20}, {1.5, 2.5, 12, 20},
		{"4", "3", 12, 20}, {true, false, 12, 20},
	} {
		g := &ToolGateway{Articles: func(_ context.Context, hours, items int) (string, error) {
			if hours != tc.wantHours || items != tc.wantItems {
				t.Errorf("args (%#v, %#v) yielded (%d, %d), want (%d, %d)", tc.hours, tc.items, hours, items, tc.wantHours, tc.wantItems)
			}
			return "{}", nil
		}}
		args, _ := json.Marshal(map[string]any{"hours": tc.hours, "maxItems": tc.items})
		if out, failed, err := g.Call(t.Context(), "fxempire_articles", args); err != nil || failed {
			t.Error(out, err)
		}
	}
}

// fxEmpireOutput is what the script writes for n articles of the measured size, about 2 kB each, one for each hour before now.
func fxEmpireOutput(n int, now time.Time) []byte {
	var articles []map[string]any
	for i := range n {
		at := now.Add(-time.Duration(i) * time.Hour)
		slug := "crude-oil-price-forecast-wti-tests-resistance-after-opec-meeting"
		link := fmt.Sprintf("/forecasts/article/%s-%d", slug, 1500000+i)
		lead := strings.Repeat(`WTI & Brent hold "support" above the 50-day average. `, 4)
		articles = append(articles, map[string]any{
			"id": 1500000 + i, "title": fmt.Sprintf("%02d Crude Oil Price Forecast: WTI Tests Resistance After OPEC+ Meeting", i), "slug": slug,
			"description": lead, "excerpt": lead, "tags": []string{"co-wti-crude-oil", "co-brent-crude-oil"}, "type": "forecasts",
			"tag": "ssr:wti-crude-oil", "commodity": "wti-crude-oil", "timestamp": at.UnixMilli(), "iso": at.UTC().Format(postStamp),
			"author": "Ann Author", "articleUrl": link, "fullUrl": "https://www.fxempire.com" + link, "textSnippet": strings.Repeat("é", 300) + lead + lead + lead,
		})
	}
	data, _ := json.MarshalIndent(map[string]any{"meta": map[string]any{"degraded": n == 0}, "articles": articles}, "", "  ")
	return data
}

func TestFourteenArticlesGiveTenWholeOnes(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	output := fxEmpireOutput(14, now)
	items, err := ReadArticles(output)
	if err != nil || len(output) < 14*2000 {
		t.Fatal(len(output), err)
	}
	g := &ToolGateway{Articles: func(_ context.Context, hours, maxItems int) (string, error) {
		return ChooseArticles(news.Kept{Missing: []string{"fxempire"}, LastRead: "then", Items: items}, hours, maxItems, now)
	}}
	ask := func(args string) []article {
		out, failed, err := g.Call(t.Context(), "fxempire_articles", []byte(args))
		_, data, _ := strings.Cut(out, `{"missing"`)
		data, _, _ = strings.Cut(`{"missing"`+data, "]}")
		var got struct{ Items []article }
		if err := json.Unmarshal([]byte(data+"]}"), &got); err != nil || failed || out != toolOutput(data+"]}") {
			t.Fatalf("%s: %v", out, err)
		}
		if err != nil || !strings.HasPrefix(data, `{"missing":["fxempire"],"lastRead":"then","items":[`) {
			t.Errorf("%s, %v", data, err)
		}
		return got.Items
	}
	if got := ask(`{"hours":72,"maxItems":20}`); len(got) < 10 || len(got) == 14 { // all 14 would not test the limit
		t.Errorf("%d articles", len(got))
	}
	got := ask(`{"hours":3,"maxItems":20}`)
	want := article{"00 Crude Oil Price Forecast: WTI Tests Resistance After OPEC+ Meeting", now,
		"https://www.fxempire.com/forecasts/article/crude-oil-price-forecast-wti-tests-resistance-after-opec-meeting-1500000", "wti-crude-oil", strings.Repeat("é", 300)}
	if len(got) != 4 || got[0] != want {
		t.Errorf("%d articles of 3 hours, first %+v", len(got), got[0])
	}
	if got := ask("{}"); len(got) < 10 {
		t.Errorf("%d articles by default, want at least 10", len(got))
	}
}

func TestReadArticlesRefusesAnOutputWithoutArticles(t *testing.T) {
	for _, output := range []string{string(fxEmpireOutput(0, time.Time{})), `{"articles":null}`, "{}", "null", "bad JSON", `{"articles":[{"iso":"private"}]}`} {
		if out, err := ReadArticles([]byte(output)); err == nil || strings.Contains(err.Error(), "private") { // the error goes into the log
			t.Errorf("%s gives %s, %v", output, out, err)
		}
	}
}
