package chat

import (
	"encoding/json"
	"errors"
	"time"
	"unicode/utf16"

	"github.com/mfittko/market-signals/platform/internal/news"
)

const articleText = 300 // characters

type article struct {
	Title      string    `json:"title"`
	Time       time.Time `json:"time"`
	URL        string    `json:"url"`
	Instrument string    `json:"instrument"`
	Text       string    `json:"text"`
}

// ReadArticles returns the articles in the output of fxempire_articles.mjs without the fields that hold the same thing
// twice. The script also ends well when FXEmpire did not answer, so an output without an article is an error.
func ReadArticles(output []byte) ([]byte, error) {
	var script struct {
		Articles []struct {
			Title, FullURL, Commodity, TextSnippet string
			ISO                                    time.Time
		}
	}
	if json.Unmarshal(output, &script) != nil {
		return nil, errors.New("the output of the script has another form") // the error of a bad time quotes the output
	}
	if len(script.Articles) == 0 {
		return nil, errors.New("no articles")
	}
	var out []article
	for _, a := range script.Articles {
		text := []rune(a.TextSnippet)
		out = append(out, article{a.Title, a.ISO, a.FullURL, a.Commodity, string(text[:min(len(text), articleText)])})
	}
	return json.Marshal(out)
}

// ChooseArticles returns the newest whole articles of the last hours as JSON that the gateway does not cut. The script
// gives the newest first.
func ChooseArticles(kept news.Kept, hours, maxItems int, now time.Time) (string, error) {
	var all []article
	if err := json.Unmarshal(kept.Items, &all); err != nil {
		return "", err
	}
	chosen, since := []article{}, now.Add(-time.Duration(hours)*time.Hour)
	answer, err := withItems(kept, chosen)
	for _, a := range all {
		if err != nil || len(chosen) == maxItems {
			break
		}
		if a.Time.Before(since) {
			continue
		}
		var next []byte
		if next, err = withItems(kept, append(chosen, a)); len(utf16.Encode([]rune(string(next)))) <= resultUnits {
			chosen, answer = append(chosen, a), next
		}
	}
	return string(answer), err
}

func withItems(kept news.Kept, items any) ([]byte, error) {
	data, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	kept.Items = data
	return json.Marshal(kept)
}

func articleLimit(value any, upper, fallback int) int {
	n, _ := value.(float64)
	if i, ok := value.(int); ok {
		n = float64(i)
	}
	if n >= 1 && n <= float64(upper) && n == float64(int(n)) {
		return int(n)
	}
	return fallback
}
