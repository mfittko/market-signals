package queue

import (
	"fmt"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/domain"
	"github.com/mfittko/market-signals/platform/internal/ledger"
	"github.com/mfittko/market-signals/platform/internal/marketdata"
	"github.com/mfittko/market-signals/platform/internal/settings"
)

func TestNoTradeBooking(t *testing.T) {
	for _, tc := range []struct {
		name, ask, reason string
		thin, off, short  bool
	}{
		{"below", "100", "", false, false, false},
		{"equal", "100.1", "", false, false, false},
		{"above", "100.11", "spread wide", false, false, false},
		{"hour", "100", "thin hour", true, false, false},
		{"both", "100.11", "spread wide, thin hour", true, false, false},
		{"off spread", "100.11", "", false, true, false},
		{"off hour", "100", "", true, true, false},
		{"off both", "100.11", "", true, true, false},
		{"missing", "", "", false, false, false},
		{"missing thin", "", "thin hour", true, false, false},
		{"short", "100.11", "", false, false, true},
		{"short thin", "100.11", "thin hour", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s := t.Context(), bookingStore(t)
			set := func(on bool) {
				_, _, err := settings.Write(ctx, s.DB, settings.FromAPI, map[string]any{"noTradeGateEnabled": on}, nil)
				must(t, err)
			}
			if tc.off {
				set(false)
			}
			at := bookingStart
			if tc.thin {
				at = at.Add(55 * time.Minute)
			}
			body := fmt.Sprintf(`{"candles":[{"time":%q,"complete":true,"mid":{"o":100,"h":101,"l":99,"c":100},"bid":{"c":99.5},"ask":{"c":%q}}]}`, at.Format(time.RFC3339), tc.ask)
			cs, err := marketdata.ParseCandles([]byte(body))
			must(t, err)
			for n := 1; n <= 10 && !tc.short; n++ {
				cs = append(cs, marketdata.Candle{Time: at.Add(-time.Duration(n) * 5 * time.Minute), Open: 100, High: 101, Low: 99, Close: 100, Complete: true})
			}
			_, err = marketdata.Upsert(ctx, s.DB, "WTICO/USD", "M5", cs)
			must(t, err)
			in, err := PreparePaperDecision([]byte(fmt.Sprintf(`{"asOf":%q,"asof":"ignored","close":100,%s`, at.Format(time.RFC3339), decisionSnapshot[1:])))
			must(t, err)
			if _, err := s.RecordDecisionOutcome(ctx, in.IdemKey, in.Payload, bookingOpen, ledger.DecisionFailed); err == nil {
				t.Fatal("invalid outcome became valid")
			}
			_, err = s.RecordDecision(ctx, in.IdemKey, in.Payload, bookingOpen)
			must(t, err)
			s, _ = reopenBook(t, s)
			set(tc.off)
			_, err = s.RecordDecision(ctx, in.IdemKey, in.Payload, bookingOpen)
			must(t, err)
			changed := bookingOpen
			changed.Stop++
			if _, err := s.RecordDecision(ctx, in.IdemKey, in.Payload, changed); err == nil {
				t.Fatal("conflicting retry accepted")
			}
			want, positions := bookingOpen, 1
			if tc.reason != "" {
				want, positions = domain.Hold(tc.reason), 0
			}
			got, _, err := s.bookingDecision(ctx, in.IdemKey, in.Instrument, in.Granularity, at)
			must(t, err)
			must(t, book(t, s, at))
			must(t, book(t, s, at))
			if got.Action != want.Action || got.Reasoning != want.Reasoning || count(t, s, "SELECT count(*) FROM ledger_positions") != positions ||
				count(t, s, "SELECT count(*) FROM ledger_requests WHERE op='mark'") != 1 {
				t.Fatalf("want %+v and %d positions, got %+v", want, positions, got)
			}
		})
	}
}

func TestNoTradeLeavesManagementAlone(t *testing.T) {
	s := bookingStore(t)
	must(t, book(t, s, recordBar(t, s, 10, 100, 99, bookingOpen, ledger.DecisionSuccessful)))
	must(t, book(t, s, recordBar(t, s, 11, 101, 99, domain.Hold("wait"), ledger.DecisionSuccessful)))
	if count(t, s, "SELECT last_mark FROM ledger_positions") != 101 || count(t, s, "SELECT count(*) FROM ledger_journal WHERE reason='wait'") != 1 {
		t.Fatal("thin hour changed a hold or mark")
	}
	must(t, book(t, s, recordBar(t, s, 12, 102, 99, domain.Decision{Action: "close", PositionID: 1}, ledger.DecisionSuccessful)))
	if count(t, s, "SELECT count(*) FROM ledger_trades") != 1 {
		t.Fatal("thin hour blocked a close")
	}
}
