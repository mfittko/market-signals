package testutil

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// VoiceEvent is a JSON message of the voice provider.
type VoiceEvent = map[string]any

// VoiceKey is the only key that VoiceDouble accepts.
const VoiceKey = "sk-test-SECRET"

// VoiceDouble is the voice provider: a WebSocket server on a pipe in memory, so a test can run on the clock of synctest.
type VoiceDouble struct {
	Answers [][]VoiceEvent  // the messages of each response.create, in order; after "stop reading" the double reads nothing for a minute
	Cancel  []VoiceEvent    // the messages of response.cancel
	Opening string          // the reply to each session.update, empty is session.updated
	Tuned   string          // the reply to each session.update with providerData.stt, empty is as for the others
	Second  []VoiceEvent    // the reply to the second session.update, nil is as for the others
	Status  int             // refuses the connection
	Out     chan VoiceEvent // sends a message, or ends the connection with the type "hang up", or with a close frame with the type "close"

	open chan struct{} // holds one value while a connection is open, so the writer of an ended one takes nothing from Out
	mu   sync.Mutex
	sent []VoiceEvent
}

type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	if c, ok := <-p; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}
func (p pipes) Close() error   { close(p); return nil }
func (p pipes) Addr() net.Addr { return &net.IPAddr{} }

// Start returns the transport to the double, and a func that ends all goroutines when no connection is open.
func (d *VoiceDouble) Start() (http.RoundTripper, func()) {
	d.Out, d.open = make(chan VoiceEvent, 100), make(chan struct{}, 1)
	return Serve(d)
}

// Serve runs h on pipes in memory and returns the transport to it, and a func that ends it.
func Serve(h http.Handler) (http.RoundTripper, func()) {
	p, srv := make(pipes, 5), &http.Server{Handler: h}
	go srv.Serve(p)
	dial := func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		p <- server
		return client, nil
	}
	transport := &http.Transport{DialContext: dial, DialTLSContext: dial}
	return transport, func() {
		transport.CloseIdleConnections()
		srv.Close()
	}
}

func (d *VoiceDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if d.Status != 0 {
		w.Header().Set("Location", "https://other.invalid/")
		http.Error(w, "refused "+r.Header.Get("Authorization"), d.Status)
		return
	}
	q := r.URL.Query()
	if r.Host != "api.inworld.ai" || r.URL.Path != "/api/v1/realtime/session" || r.Header.Get("Authorization") != "Basic "+VoiceKey || len(q.Get("key")) != 36 || q.Get("protocol") != "realtime" {
		http.Error(w, "wrong request", http.StatusBadRequest)
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	d.open <- struct{}{}
	ctx, cancel := context.WithCancel(r.Context())
	ended := make(chan struct{})
	defer func() {
		cancel()
		conn.CloseNow()
		<-ended
		<-d.open
	}()
	go func() { // a writer of its own, as the network between the two sides
		defer close(ended)
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-d.Out:
				if e["type"] == "hang up" {
					conn.CloseNow()
				} else if e["type"] == "close" {
					conn.Close(websocket.StatusInternalError, "refused "+VoiceKey)
				} else if wsjson.Write(r.Context(), conn, e) != nil {
					return
				}
			}
		}
	}()
	conn.SetReadLimit(1 << 20)
	responses := 0
	for {
		var m VoiceEvent
		if wsjson.Read(r.Context(), conn, &m) != nil {
			return
		}
		d.mu.Lock()
		d.sent = append(d.sent, m)
		n := len(d.sent)
		d.mu.Unlock()
		var reply []VoiceEvent
		switch m["type"] {
		case "session.update":
			reply = []VoiceEvent{{"type": "session.updated"}}
			opening := d.Opening
			if d.Tuned != "" && Tuning(m) != nil {
				opening = d.Tuned
			}
			if opening != "" {
				reply = []VoiceEvent{{"type": opening, "error": VoiceEvent{"code": "stt_invalid_argument", "message": "refused " + VoiceKey}}}
			}
			if d.Second != nil && d.Count("session.update") == 2 {
				reply = d.Second
			}
		case "conversation.item.create":
			reply = []VoiceEvent{{"type": "conversation.item.added", "item": VoiceEvent{"id": "item-" + string(rune('a'+n))}}}
		case "response.create":
			reply = d.Answers[responses]
			responses++
		case "response.cancel":
			reply = d.Cancel
		}
		for _, e := range reply {
			if e["type"] == "stop reading" {
				time.Sleep(time.Minute)
				continue
			}
			select {
			case d.Out <- e:
			case <-ended: // nobody sends it any more
				return
			}
		}
	}
}

// Messages are the messages that the double got.
func (d *VoiceDouble) Messages() []VoiceEvent {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sent)
}

// Count is the number of messages of one type that the double got.
func (d *VoiceDouble) Count(kind string) (n int) {
	for _, m := range d.Messages() {
		if m["type"] == kind {
			n++
		}
	}
	return n
}

// Tuning is the branch providerData.stt of a session.update, or nil.
func Tuning(update VoiceEvent) any {
	return update["session"].(VoiceEvent)["providerData"].(VoiceEvent)["stt"]
}

// Created is the first message of each response.
var Created = VoiceEvent{"type": "response.created"}

func Played(sound string) VoiceEvent {
	return VoiceEvent{"type": "response.output_audio.delta", "delta": base64.StdEncoding.EncodeToString([]byte(sound))}
}
func Said(text string) VoiceEvent {
	return VoiceEvent{"type": "response.output_audio_transcript.delta", "delta": text}
}
func SaidAll(text string) VoiceEvent {
	return VoiceEvent{"type": "response.output_audio_transcript.done", "transcript": text}
}
func Called(id, name, args string) VoiceEvent {
	return VoiceEvent{"type": "response.function_call_arguments.done", "call_id": id, "name": name, "arguments": args}
}
func Done(status string, usage VoiceEvent) VoiceEvent {
	return VoiceEvent{"type": "response.done", "response": VoiceEvent{"status": status, "usage": usage}}
}
func Used(in, out, characters int) VoiceEvent {
	return VoiceEvent{"input_tokens": in, "output_tokens": out, "tts": VoiceEvent{"characters": characters}}
}
