package chat

import "encoding/json"

// fxEmpireArticles mirrors the chat wrapper in scripts/signal-server.mjs.
// The source applies the lookback and cap before returning its JSON.
func fxEmpireArticles(hours, maxItems any, source func(hours, maxItems int) (string, error)) (string, error) {
	out, err := source(articleLimit(hours, 72, 12), articleLimit(maxItems, 20, 6))
	if err != nil {
		return "", err
	}
	var result map[string]json.RawMessage
	if json.Unmarshal([]byte(out), &result) != nil || result == nil {
		return out, nil
	}
	var articles []json.RawMessage
	if raw := result["articles"]; raw != nil && (json.Unmarshal(raw, &articles) != nil || len(articles) > 0) {
		return out, nil
	}
	result["note"] = json.RawMessage(`"No articles in the window from either the live SSR source or the legacy hub. Use web search for current market news instead of retrying."`)
	data, err := json.Marshal(result)
	return string(data), err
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
