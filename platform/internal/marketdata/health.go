package marketdata

import (
	"sync/atomic"
	"time"
)

// FeedSnapshot is the candle keeper's state at the end of one tick. It is not changed after it is stored.
type FeedSnapshot struct {
	Started time.Time // when the tick started, before its first read of a price or of the operator's choice
	At      time.Time // when the tick ended
	Failing []string  // combos without a source, whose keep or last probe step failed or that are in backoff, in the order of the tick
	Stale   []string  // combos not idle whose newest bar opened more than 3 bars before the tick, in the order of the tick
	Changed []string  // pairs of a new source whose prices have changed their basis, in the order of the tick
}

// FeedHealth holds the keeper's newest snapshot. The keeper stores it and the health route loads it. A nil or
// empty FeedHealth reports nothing.
type FeedHealth struct{ p atomic.Pointer[FeedSnapshot] }

func (h *FeedHealth) Store(s FeedSnapshot) {
	if h != nil {
		h.p.Store(&s)
	}
}

// Load is the newest snapshot, or nil on a nil FeedHealth or before the first store.
func (h *FeedHealth) Load() *FeedSnapshot {
	if h == nil {
		return nil
	}
	return h.p.Load()
}
