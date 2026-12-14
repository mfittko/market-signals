package queue

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

type ShadowBar struct {
	Instrument, Granularity string
	At                      time.Time // scheduled bar start
}

// ShadowOutcome carries the caller's canonical paper result. Both engines must
// use the same encoding and omit engine-local IDs. Values compare byte for byte.
type ShadowOutcome struct {
	ShadowBar
	Value string
}

// ShadowDiff uses nil for a missing record. An empty value is still a result.
type ShadowDiff struct {
	ShadowBar
	Node, Go *string
}

// CompareShadow reports only differing bars, ordered by instrument, granularity
// and UTC instant. Each engine may supply at most one result per bar.
func CompareShadow(node, goBars []ShadowOutcome) ([]ShadowDiff, error) {
	bars := make(map[ShadowBar][2]*string)
	for side, records := range [][]ShadowOutcome{node, goBars} {
		for _, record := range records {
			key := record.ShadowBar
			key.At = key.At.UTC()
			values := bars[key]
			if values[side] != nil {
				return nil, fmt.Errorf("duplicate %s outcome for %s %s at %s", [2]string{"Node", "Go"}[side], key.Instrument, key.Granularity, key.At)
			}
			values[side] = new(record.Value)
			bars[key] = values
		}
	}
	var report []ShadowDiff
	for bar, values := range bars {
		nodeValue, goValue := values[0], values[1]
		if nodeValue == nil || goValue == nil || *nodeValue != *goValue {
			report = append(report, ShadowDiff{bar, nodeValue, goValue})
		}
	}
	slices.SortFunc(report, func(a, b ShadowDiff) int {
		return cmp.Or(cmp.Compare(a.Instrument, b.Instrument), cmp.Compare(a.Granularity, b.Granularity), a.At.Compare(b.At))
	})
	return report, nil
}
