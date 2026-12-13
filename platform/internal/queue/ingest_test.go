package queue

import (
	"encoding/json"
	"errors"
	"reflect"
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

func TestIngestMonitorReplayWithAnotherPayloadKeepsTheFirstRuns(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	wake := func(price string) (IngestResult, error) {
		return s.Ingest(ctx, IngestInput{IdemKey: "wake:7:stop:1767261600", Instrument: "WTICO/USD", Granularity: "M5", Event: "tripwire", Source: "monitor", Payload: json.RawMessage(`{"close":` + price + `}`)})
	}
	first, err := wake("70.1")
	if err != nil || len(first.Runs) != 1 {
		t.Fatalf("first wake: %v %+v", err, first)
	}
	again, err := wake("70.4")
	if err != nil || again.NewSnap || !reflect.DeepEqual(again.Runs, []RunRef{{RunID: first.Runs[0].RunID, AgentID: "a1"}}) {
		t.Fatalf("a wake replay with a fresh price must return the first runs and no error: %v %+v", err, again)
	}
}

func TestIngestEngineReplayComparesTheGivenDigest(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	send := func(dg, body string) (IngestResult, error) {
		return s.Ingest(ctx, IngestInput{IdemKey: "e1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: json.RawMessage(body), Digest: dg})
	}
	first, err := send("d1", `{"close":1}`)
	if err != nil || len(first.Runs) != 1 {
		t.Fatalf("first delivery: %v %+v", err, first)
	}
	var stored string
	if err := s.DB.QueryRowContext(ctx, `SELECT digest FROM snapshots WHERE idem_key='e1'`).Scan(&stored); err != nil || stored != "d1" {
		t.Fatalf("the given digest replaces the payload digest: %v %q", err, stored)
	}
	if again, err := send("d1", `{"close":1,"indicatorsSource":"store"}`); err != nil || len(again.Runs) != 1 || again.Runs[0].RunID != first.Runs[0].RunID {
		t.Fatalf("the same digest keeps today's answer: %v %+v", err, again)
	}
	if _, err := send("d2", `{"close":1}`); !errors.Is(err, ErrDigestConflict) {
		t.Fatalf("another digest on an engine key: err = %v, want ErrDigestConflict", err)
	}
}

func TestIngestLateReplayOutgrowsSnapshotLimit(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	const prefix, suffix = `{"pad":"`, `","late":true,"lagMs":999999}`
	pad := strings.Repeat("x", MaxSnapshotBytes-len(prefix)-len(suffix))
	first := prefix + pad + suffix
	in := IngestInput{IdemKey: "late", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine",
		Payload: json.RawMessage(first), NoRuns: true, Digest: Digest(json.RawMessage(prefix + pad + `"}`))}
	original, err := s.Ingest(ctx, in)
	if err != nil || !original.NewSnap || original.SnapshotID == 0 || original.Runs != nil {
		t.Fatalf("first delivery: %+v %v", original, err)
	}
	in.Payload = json.RawMessage(strings.Replace(first, "999999", "1000000", 1))
	if replay, err := s.Ingest(ctx, in); err != nil || replay.NewSnap || replay.SnapshotID != original.SnapshotID || replay.Runs != nil {
		t.Fatalf("oversized retry: %+v %v", replay, err)
	}
	for _, tc := range []struct {
		key, source, digest string
		want                error
	}{
		{"late", "engine", "changed", ErrDigestConflict},
		{"new", "engine", in.Digest, ErrSnapshotTooLarge},
		{"late", "engine", "", ErrSnapshotTooLarge},
		{"late", "monitor", in.Digest, ErrSnapshotTooLarge},
	} {
		in.IdemKey, in.Source, in.Digest = tc.key, tc.source, tc.digest
		if _, err := s.Ingest(ctx, in); !errors.Is(err, tc.want) {
			t.Errorf("%s %s: got %v, want %v", tc.key, tc.source, err, tc.want)
		}
	}
	var stored string
	if err := s.DB.QueryRowContext(ctx, `SELECT payload FROM snapshots WHERE id=? AND (SELECT count(*) FROM snapshots)=1`, original.SnapshotID).Scan(&stored); err != nil || stored != first {
		t.Fatalf("original snapshot changed: %v", err)
	}
}

func TestIngestNoRunsStoresTheSnapshotOnly(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	res, err := s.Ingest(ctx, IngestInput{IdemKey: "late", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: payload(), NoRuns: true, AgentID: "a1"})
	if err != nil || !res.NewSnap || res.SnapshotID == 0 || res.Runs != nil {
		t.Fatalf("NoRuns stores the snapshot and enqueues nothing, AgentID included: %v %+v", err, res)
	}
	var runs int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("runs: %v %d", err, runs)
	}
}

func TestIngestNoRunsReplayReturnsTheFirstRuns(t *testing.T) {
	s, ctx := lite(t)
	must(t, s.UpsertAgent(ctx, agent("a1")))
	send := func(noRuns bool) (IngestResult, error) {
		return s.Ingest(ctx, IngestInput{IdemKey: "e1", Instrument: "WTICO/USD", Granularity: "M5", Event: "flip", Source: "engine", Payload: payload(), NoRuns: noRuns})
	}
	first, err := send(false)
	if err != nil || len(first.Runs) != 1 {
		t.Fatalf("first delivery: %v %+v", err, first)
	}
	again, err := send(true)
	if err != nil || again.NewSnap || !reflect.DeepEqual(again.Runs, []RunRef{{RunID: first.Runs[0].RunID, AgentID: "a1"}}) {
		t.Fatalf("a NoRuns replay of an on-time key must return the first runs: %v %+v", err, again)
	}
}
