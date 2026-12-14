package marketdata

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Endpoint is the FXEmpire OANDA candles URL the Node engine fetches.
const Endpoint = "https://p.fxempire.com/oanda/candles/latest"

// Fetch requests candles with the Node engine's query and headers. Mismatched response metadata excludes quotes. A zero
// from requests the newest count bars; otherwise the bars start at from. A non-2xx status is an error that
// names it. The caller's client sets the timeout, and there is no retry.
func Fetch(ctx context.Context, client *http.Client, endpoint, instrument, granularity string, count int, from time.Time) ([]Candle, error) {
	q := url.Values{"instrument": {instrument}, "granularity": {granularity}, "count": {strconv.Itoa(count)}, "alignmentTimezone": {"UTC"}}
	if !from.IsZero() {
		q.Set("from", from.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("accept", "application/json,*/*")
	req.Header.Set("user-agent", "Mozilla/5.0 (market-signals; supertrend)")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("candles %s|%s: HTTP %d", instrument, granularity, resp.StatusCode)
	}
	// 2500 rows are far below 16 MB; a longer body is cut and then fails to parse.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("candles %s|%s: %w", instrument, granularity, err)
	}
	return parseCandles(body, instrument, granularity)
}
