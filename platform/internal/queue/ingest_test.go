package queue

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIngestRefusesAPayloadThatIsNotJSON(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	_, err := s.Ingest(ctx, IngestInput{IdemKey: "bad", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: json.RawMessage(`not json`)})
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("Ingest of a non-JSON payload: err = %v, want a CHECK error", err)
	}
	var snaps, runs int
	if err := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM snapshots), (SELECT count(*) FROM runs)`).Scan(&snaps, &runs); err != nil {
		t.Fatal(err)
	}
	if snaps != 0 || runs != 0 {
		t.Fatalf("after the refused ingest: %d snapshots, %d runs; want none", snaps, runs)
	}
}
