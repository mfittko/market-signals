// Package alert delivers alert events through adapters. Each alert gets one stored delivery row per enabled
// adapter, written in the producer's transaction and sent by the api dispatcher with bounded retries.
package alert

import (
	"context"
	"time"
)

// Event is one alert. Kind is a plain string; each producer defines its own kinds.
type Event struct {
	Kind       string    `json:"kind"`
	Instrument string    `json:"instrument"`
	Timeframe  string    `json:"timeframe"`
	BarTime    time.Time `json:"barTime"`
	Message    string    `json:"message"`
	DeepLink   string    `json:"deepLink"`
	Language   string    `json:"language,omitempty"`
}

// ID is <instrument>|<timeframe>|<bar time RFC 3339 UTC>|<kind>, so one bar and kind give one alert.
func (e Event) ID() string {
	return e.Instrument + "|" + e.Timeframe + "|" + e.BarTime.UTC().Format(time.RFC3339) + "|" + e.Kind
}

// Adapter sends one event to one target. The dispatcher bounds each call through ctx; an adapter has no
// timeout of its own.
type Adapter interface {
	Name() string
	Send(ctx context.Context, ev Event) error
}
