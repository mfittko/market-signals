package search

import (
	"fmt"
	"strings"
	"testing"
)

// listedNames are as many made-up stocks as the list of Alpaca is expected to hold.
func listedNames() []Item {
	first := strings.Fields("Acme Northern Pacific Global Summit Coastal Community Commerce River Golden United Precision Vertex Harbor Liberty Evergreen")
	second := strings.Fields("Bancshares Therapeutics Energy Holdings Semiconductor Pharma Industries Logistics Realty Software Foods Mining")
	form := []string{"Inc. Common Stock", "Corporation Class A Common Stock", "Limited Ordinary Shares", "ETF", "plc American Depositary Shares", "Ltd. (The) Common Shares"}
	out := make([]Item, 13_000)
	for i := range out {
		ticker := string([]byte{byte('A' + i/676%26), byte('A' + i/26%26), byte('A' + i%26), byte('A' + i/17576%26)})
		out[i] = Item{Symbol: ticker, Ticker: ticker, Name: fmt.Sprintf("%s %s %d %s", first[i%len(first)], second[i/7%len(second)], i, form[i/11%len(form)]), Fund: form[i/11%len(form)] == "ETF"}
	}
	return out
}

func BenchmarkNames(b *testing.B) {
	names := NewIndex(listedNames())
	for _, text := range []string{"co", "coca", "community bancshares", "zzzz"} {
		b.Run(text, func(b *testing.B) {
			for b.Loop() {
				names.FindNames(text)
			}
		})
	}
}
