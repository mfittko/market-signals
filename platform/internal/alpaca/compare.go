package alpaca

import (
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
)

// finalStatus holds the statuses after which an order does not change. Every other status counts as open.
var finalStatus = map[string]bool{"filled": true, "canceled": true, "expired": true, "rejected": true, "replaced": true}

var symbolForm = regexp.MustCompile(`^[A-Za-z0-9./-]{1,30}$`)

// shown returns a text of Alpaca only when it has the form, so a stored text is short and holds no free text.
func shown(form *regexp.Regexp, text, name string) string {
	if form.MatchString(text) {
		return text
	}
	return "unknown " + name
}

func (o order) text() string {
	return strings.Join([]string{shown(wordForm, o.Side, "side"), shown(valueForm, string(o.Qty), "quantity"), shown(symbolForm, o.Symbol, "symbol"),
		shown(wordForm, o.Type, "type"), shown(wordForm, o.TimeInForce, "time in force")}, " ")
}

func (r Record) text() string {
	return strings.Join([]string{r.Side, r.Qty, r.Symbol, r.Type, r.TimeInForce}, " ")
}

func sameNumber(a, b string) bool {
	x, okX := new(big.Rat).SetString(a)
	y, okY := new(big.Rat).SetString(b)
	return okX && okY && x.Cmp(y) == 0
}

func (r Record) sameContent(o order) bool {
	return r.Symbol == o.Symbol && r.Side == o.Side && r.Type == o.Type && r.TimeInForce == o.TimeInForce && sameNumber(r.Qty, string(o.Qty))
}

// usable tells whether our order as Alpaca sent it can be stored.
func (o order) usable() bool {
	return AccountID.MatchString(o.ID) && wordForm.MatchString(o.Status) && o.FilledQty != ""
}

// compare returns our order as Alpaca has it, or nil, and the difference between our record and the account, or "".
// The account is expected to hold only our order when it is known at Alpaca, and one long position with its filled
// quantity. The text does not depend on the order of the lists, so two rounds with the same difference give the same text.
func compare(ours *Record, orders []order, positions []Position) (match *order, difference string, err error) {
	var found []string
	add := func(what, here, there string) {
		found = append(found, fmt.Sprintf("%s: %s in our record, %s at Alpaca", what, here, there))
	}
	known, filled := ours != nil && ours.State == "known", "0"
	if known {
		filled = ours.FilledQty
	}
	for i, o := range orders {
		// a second order with our ID is another order
		if known && match == nil && o.ClientID == ours.ID && (ours.AlpacaID == "" || o.ID == ours.AlpacaID) {
			match = &orders[i]
			continue
		}
		add("order", "none", o.text())
	}
	switch {
	case !known:
	case match == nil:
		add("order", ours.text(), "none")
	case !ours.sameContent(*match):
		add("order", ours.text(), match.text())
		match = nil
	case !match.usable():
		return nil, "", ErrUnreachable
	default:
		filled = string(match.FilledQty)
	}
	held := false
	for _, p := range positions {
		here := "none"
		if known && !held && p.Symbol == ours.Symbol {
			held, here = true, "long "+filled
			if p.Side == "long" && sameNumber(filled, string(p.Qty)) {
				continue
			}
		}
		add("position "+shown(symbolForm, p.Symbol, "symbol"), here, shown(wordForm, p.Side, "side")+" "+string(p.Qty))
	}
	if known && !held && !sameNumber(filled, "0") {
		add("position "+ours.Symbol, "long "+filled, "none")
	}
	slices.Sort(found)
	if more := len(found) - 3; more > 0 {
		found = append(found[:3], fmt.Sprintf("%d more", more))
	}
	return match, strings.Join(found, "; "), nil
}
