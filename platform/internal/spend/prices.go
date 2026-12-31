package spend

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LiteLLM is the priced_as value of a model with a price from the LiteLLM price list.
const LiteLLM = "litellm"

const (
	maxListBytes   = 32 << 20
	minListEntries = 1000
)

// listURL is a variable for the tests only.
var listURL = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

// copyFile is a reduced copy of the LiteLLM price list, under the MIT license in LICENSE.litellm.
//
//go:embed litellm-prices.json.gz
var copyFile []byte

// copyList is the embedded copy. A damaged copy is a defect of the build, which the tests of this package find.
var copyList = sync.OnceValue(func() priceList {
	zr, err := gzip.NewReader(bytes.NewReader(copyFile))
	if err != nil {
		panic(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		panic(err)
	}
	l, err := parseList(raw)
	if err != nil {
		panic(err)
	}
	return l
})

// publicList is the last good read of the public list, or nil. It is lost at a restart, and the copy counts until the next read.
var publicList atomic.Pointer[priceList]

type listed struct {
	key string // in lower case
	Price
}

type priceList []listed

// parseList reads the format of LiteLLM. It skips each entry that is damaged, not for text, or outside 0.005 to 1,000 USD per
// million tokens, so a price of 0 never makes a paid call free.
func parseList(raw []byte) (priceList, error) {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	counts := func(perToken float64) bool { return perToken >= 0.005/1e6 && perToken <= 1000/1e6 }
	var l priceList
	for key, entry := range entries {
		var e struct {
			Mode   string  `json:"mode"`
			Input  float64 `json:"input_cost_per_token"`
			Output float64 `json:"output_cost_per_token"`
		}
		if json.Unmarshal(entry, &e) != nil || !counts(e.Input) || !counts(e.Output) {
			continue
		}
		switch e.Mode {
		case "chat", "responses", "completion":
			l = append(l, listed{strings.ToLower(key), Price{InputPerMTok: e.Input * 1e6, OutputPerMTok: e.Output * 1e6}})
		}
	}
	return l, nil
}

// find returns the highest input and the highest output price of the keys that are the name or end in "/" and the name. Without
// such a key, it removes the first part of the name and tries again.
func (l priceList) find(name string) (p Price, ok bool) {
	for name = strings.ToLower(name); name != "" && !ok; _, name, _ = strings.Cut(name, "/") {
		for _, e := range l {
			if e.key == name || strings.HasSuffix(e.key, "/"+name) {
				p, ok = highest(p, e.Price), true
			}
		}
	}
	return p, ok
}

func highest(a, b Price) Price {
	return Price{InputPerMTok: max(a.InputPerMTok, b.InputPerMTok), OutputPerMTok: max(a.OutputPerMTok, b.OutputPerMTok)}
}

// listPrice looks up the model in the public list and in the copy. When both know it, the public price counts only from 1/4 to 4
// times the price of the copy, because a wrong or tampered entry could otherwise switch the daily limit off.
func listPrice(model string) (Price, bool) {
	known, inCopy := copyList().find(model)
	l := publicList.Load()
	if l == nil {
		return known, inCopy
	}
	p, ok := l.find(model)
	if !ok {
		return known, inCopy
	}
	if inCopy {
		p.InputPerMTok = min(max(p.InputPerMTok, known.InputPerMTok/4), known.InputPerMTok*4)
		p.OutputPerMTok = min(max(p.OutputPerMTok, known.OutputPerMTok/4), known.OutputPerMTok*4)
	}
	return p, true
}

// RunPrices reads the public list one minute after the start and then every 24 hours, until ctx ends. A failed read keeps the
// present list.
func RunPrices(ctx context.Context, client *http.Client, log *slog.Logger) {
	for wait := time.Minute; ; wait = 24 * time.Hour {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		l, err := readList(ctx, client)
		if err == nil {
			publicList.Store(&l)
		} else if ctx.Err() == nil {
			log.Warn("the LiteLLM price list could not be read; the present prices stay", "err", err)
		}
	}
}

func readList(ctx context.Context, client *http.Client) (priceList, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxListBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxListBytes {
		return nil, fmt.Errorf("the list has more than %d bytes", maxListBytes)
	}
	l, err := parseList(raw)
	if err != nil {
		return nil, err
	}
	if len(l) < minListEntries {
		return nil, fmt.Errorf("the list has only %d usable prices", len(l))
	}
	return l, nil
}
