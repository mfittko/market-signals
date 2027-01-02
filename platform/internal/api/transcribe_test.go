package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mfittko/market-signals/platform/internal/queue"
	"github.com/mfittko/market-signals/platform/internal/settings"
	"github.com/mfittko/market-signals/platform/internal/testutil"
)

type speechStub func(*http.Request) *http.Response

func (f speechStub) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	return f(r), r.Context().Err()
}

func TestSpeechTokens(t *testing.T) {
	for _, c := range []struct {
		name, usage   string
		clip          int
		input, output int64
		estimated     bool
	}{
		{"tokens", `{"type":"tokens","input_tokens":200,"output_tokens":100}`, 1, 200, 100, false},
		{"seconds", `{"type":"duration","seconds":90}`, 1, 1500, 0, true},
		{"part of a token", `{"seconds":1}`, 1, 17, 0, true},
		{"a day", `{"seconds":86400}`, 1, 1_440_000, 0, true},
		{"no usage, one full minute", "", 240_000, 1000, 0, true},
		{"no usage, a started minute", "", 240_001, 2000, 0, true},
		{"null", "null", 1, 1000, 0, true},
		{"empty", "{}", 1, 1000, 0, true},
		{"wrong type", `"many"`, 1, 1000, 0, true},
		{"negative input", `{"input_tokens":-1,"output_tokens":5}`, 1, 1000, 0, true},
		{"negative output", `{"input_tokens":5,"output_tokens":-1}`, 1, 1000, 0, true},
		{"no output", `{"input_tokens":5}`, 1, 1000, 0, true},
		{"no input", `{"output_tokens":5}`, 1, 1000, 0, true},
		{"zero tokens", `{"input_tokens":0,"output_tokens":0}`, 1, 1000, 0, true},
		{"zero seconds", `{"seconds":0}`, 1, 1000, 0, true},
		{"negative seconds", `{"seconds":-5}`, 1, 1000, 0, true},
		{"huge seconds", `{"seconds":1e300}`, 1, 1000, 0, true},
	} {
		input, output, estimated := speechTokens(json.RawMessage(c.usage), c.clip)
		if input != c.input || output != c.output || estimated != c.estimated {
			t.Errorf("%s: got %d %d %v", c.name, input, output, estimated)
		}
	}
}

func TestTranscribeSpend(t *testing.T) {
	db := testutil.DB(t)
	var log bytes.Buffer
	s := New(Config{STTBin: filepath.Join(t.TempDir(), "wrapper")}, queue.NewDB(db), slog.New(slog.NewTextHandler(&log, nil)))
	if err := os.WriteFile(s.cfg.STTBin, []byte("#!/bin/sh\necho hello\n"), 0700); err != nil {
		t.Fatal(err)
	}
	configure := func(patch map[string]any) {
		t.Helper()
		if _, _, err := settings.Write(t.Context(), db, settings.FromAPI, patch, nil); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	calls, status, reply := 0, 200, ""
	stop := func() {}
	s.sttTransport = speechStub(func(*http.Request) *http.Response {
		calls++
		stop()
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(reply))}
	})
	send := func(ctx context.Context, clip, want int) string {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, "POST", "http://localhost/api/v1/transcribe", strings.NewReader(strings.Repeat("x", clip)))
		r.Header.Set("Content-Type", "audio/webm")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want || (want == 200 && !strings.Contains(w.Body.String(), `"hello"`)) {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	type row struct {
		site, provider, model, as string
		input, output             int64
		estimated                 bool
	}
	// check reads the rows since the last check and removes them.
	check := func(name string, want *row, cost float64) {
		t.Helper()
		rows, err := db.Query(`SELECT call_site, provider, model, priced_as, prompt_tokens, completion_tokens, estimated, cost_usd FROM model_spend`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []row
		var paid float64
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.site, &r.provider, &r.model, &r.as, &r.input, &r.output, &r.estimated, &paid); err != nil {
				t.Fatal(err)
			}
			got = append(got, r)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if want == nil && len(got) != 0 || want != nil && (len(got) != 1 || got[0] != *want || math.Abs(paid-cost) > 1e-9) {
			t.Fatalf("%s: got %+v at %v, want %+v at %v", name, got, paid, want, cost)
		}
		exec("DELETE FROM model_spend")
	}
	speech := func(input, output int64, estimated bool) *row {
		return &row{"speech", "https://api.openai.com/v1/audio/transcriptions", "gpt-transcribe", "speech", input, output, estimated}
	}
	configure(map[string]any{"sttOpenaiKey": "speech-secret"})

	for _, c := range []struct {
		name, reply        string
		status, clip, code int
		want               *row
		cost               float64
	}{
		{"tokens", `{"text":"hello","usage":{"type":"tokens","input_tokens":200,"output_tokens":100}}`, 200, 1, 200, speech(200, 100, false), 0.0022},
		{"seconds", `{"text":"hello","usage":{"type":"duration","seconds":90}}`, 200, 1, 200, speech(1500, 0, true), 0.009},
		{"no usage", `{"text":"hello"}`, 200, 240_001, 200, speech(2000, 0, true), 0.012},
		{"negative tokens", `{"text":"hello","usage":{"input_tokens":-1,"output_tokens":-1}}`, 200, 1, 200, speech(1000, 0, true), 0.006},
		{"malformed body", `{"text":`, 200, 1, 502, speech(1000, 0, true), 0.006},
		{"no text but usage", `{"usage":{"input_tokens":200,"output_tokens":100}}`, 200, 1, 502, speech(200, 100, false), 0.0022},
		{"other status", `{"text":"hello","usage":{"input_tokens":200,"output_tokens":100}}`, 500, 1, 502, nil, 0},
	} {
		status, reply = c.status, c.reply
		send(t.Context(), c.clip, c.code)
		check(c.name, c.want, c.cost)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop = cancel
	send(ctx, 1, 502)
	stop = func() {}
	check("cancelled by the caller", speech(1000, 0, true), 0.006)

	expired, cancelExpired := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancelExpired()
	if _, err := s.openAITranscript(expired, "speech-secret", "", []byte("x"), "audio/webm", "webm"); err == nil {
		t.Fatal("an expired request returned a text")
	}
	check("timed out", speech(1000, 0, true), 0.006)

	status, reply = 200, `{"text":"hello"}`
	exec("CREATE TRIGGER refuse_spend BEFORE INSERT ON model_spend BEGIN SELECT RAISE(ABORT, 'store refused'); END")
	send(t.Context(), 1, 200)
	exec("DROP TRIGGER refuse_spend")
	check("row not stored", nil, 0)
	if !strings.Contains(log.String(), "speech spend unrecorded") || !strings.Contains(log.String(), "store refused") || strings.Contains(log.String(), "speech-secret") {
		t.Fatal("the failed row is not logged", log.String())
	}

	exec(`INSERT INTO model_spend (call_site, provider, model, priced_as, prompt_tokens, completion_tokens, cost_usd)
		VALUES ('agent', 'p', 'm', 'm', 0, 0, 5)`)
	calls = 0
	refusal := send(t.Context(), 1, 429)
	if calls != 0 || !strings.Contains(refusal, "after 00:00 UTC") || !strings.Contains(refusal, "raise the daily limit") {
		t.Fatal("the limit did not stop the clip", calls, refusal)
	}
	exec("ALTER TABLE model_spend RENAME TO hidden")
	send(t.Context(), 1, 500)
	exec("ALTER TABLE hidden RENAME TO model_spend")
	if calls != 0 {
		t.Fatal("a clip was sent although the spend of the day is unknown")
	}
	configure(map[string]any{"sttMode": "local"})
	send(t.Context(), 1, 200)
	if calls != 0 {
		t.Fatal("local mode reached cloud")
	}
	check("limit and local", &row{"agent", "p", "m", "m", 0, 0, false}, 5)
}

func TestTranscribe(t *testing.T) {
	db := testutil.DB(t)
	s := New(Config{}, queue.NewDB(db), slog.Default())
	configure := func(patch map[string]any) {
		t.Helper()
		if _, _, err := settings.Write(t.Context(), db, settings.FromAPI, patch, nil); err != nil {
			t.Fatal(err)
		}
	}
	configure(map[string]any{"OPENAI_API_KEY": "chat-secret", "sttOpenaiBaseUrl": "https://other.invalid"})
	// Four mono 8-bit PCM samples at 8 kHz.
	clip := "RIFF(\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x40\x1f\x00\x00\x40\x1f\x00\x00\x01\x00\x08\x00data\x04\x00\x00\x00\x80\x90\x80\x70"
	calls, model := 0, "gpt-transcribe"
	status, reply := 200, "{\"text\":\" hello \"}"
	s.sttTransport = speechStub(func(r *http.Request) *http.Response {
		calls++
		if r.Method != "POST" || r.URL.String() != "https://api.openai.com/v1/audio/transcriptions" || r.Header.Get("Authorization") != "Bearer speech-secret" {
			t.Fatal("wrong endpoint or credential")
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || string(data) != clip || header.Filename != "audio.wav" || r.FormValue("model") != model {
			t.Fatal("wrong clip or model", err)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(reply)), Header: http.Header{"Location": {"https://other.invalid"}}}
	})
	post := func(media, origin string, body io.Reader, want int, text string, extraTypes ...string) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://localhost/api/v1/transcribe?sttBin=/bin/false", body)
		if media != "" {
			r.Header.Add("Content-Type", media)
		}
		for _, value := range extraTypes {
			r.Header.Add("Content-Type", value)
		}
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		var out struct {
			OK    bool
			Text  string
			Error string
		}
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.OK != (want == 200) || out.Text != text || (want != 200 && out.Error == "") || strings.Contains(w.Body.String(), "secret") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	send := func(code int, text string) {
		t.Helper()
		post("audio/wav", "http://localhost", strings.NewReader(clip), code, text)
	}
	send(400, "") // the chat key cannot stand in for the STT key
	configure(map[string]any{"sttOpenaiKey": " speech-secret "})
	post("audio/wav", "", strings.NewReader(clip), 415, "", "text/plain")
	for _, media := range []string{"", "text/plain", "audio/unknown", "audio/webm;codecs="} {
		post(media, "", strings.NewReader(clip), 415, "")
	}
	post("audio/webm;codecs=opus", "https://other.invalid", strings.NewReader(clip), 403, "")
	oversized := io.MultiReader(strings.NewReader(strings.Repeat("x", 25<<20)), strings.NewReader("x"))
	post("audio/webm;codecs=opus", "", oversized, 413, "")
	post("audio/wav", "", strings.NewReader(""), 400, "")
	if calls != 0 {
		t.Fatal("refused upload reached cloud")
	}
	post("Audio/WAV; codecs=\"pcm\"", "", strings.NewReader(clip), 200, "hello")
	model = "gpt-4o-mini-transcribe" // each later request must name the stored model
	configure(map[string]any{"sttModel": model})
	status, reply = 401, "speech-secret"
	send(502, "")
	status, reply = 200, "{\"text\":\"speech-secret\"}"
	send(502, "")
	invalid := []string{"null", "{}", `{"text":null}`, `{"text":"ok"} junk`, `{"text":"ok"}` + strings.Repeat(" ", transcriptLimit)}
	for _, malformed := range invalid {
		reply = malformed
		send(502, "")
	}
	status, reply = 307, ""
	send(502, "")
	if calls != 4+len(invalid) {
		t.Fatal("unexpected cloud calls", calls)
	}

	configure(map[string]any{"sttMode": "local"})
	r := httptest.NewRequest("PATCH", "http://localhost/api/v1/settings", strings.NewReader("{\"sttBin\":\"/bin/true\"}"))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal("HTTP accepted sttBin", w.Code)
	}
	send(400, "")
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	s.cfg.STTBin = filepath.Join(dir, "wrapper")
	send(502, "")
	if err := os.WriteFile(s.cfg.STTBin, []byte("#!/bin/sh\n[ \"$(wc -c < \"$1\")\" -eq 48 ] && echo local\n"), 0700); err != nil {
		t.Fatal(err)
	}
	send(200, "local")
	configure(map[string]any{"sttMode": "openai", "sttOpenaiKey": nil})
	send(400, "")
	configure(map[string]any{"sttMode": nil})
	send(200, "local")
	if err := os.WriteFile(s.cfg.STTBin, []byte("#!/bin/sh\nhead -c 8388609 /dev/zero\n"), 0700); err != nil {
		t.Fatal(err)
	}
	send(502, "")
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	send(502, "")
	db.Close()
	send(500, "")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || calls != 4+len(invalid) {
		t.Fatal("temp audio retained or local mode reached cloud", files, calls, err)
	}
}

func TestLocalTranscriptStopsChild(t *testing.T) {
	for _, mode := range []string{"cancel", "exit"} {
		t.Run(mode, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "wrapper")
			if err := syscall.Mkfifo(bin+".pipe", 0600); err != nil {
				t.Fatal(err)
			}
			pipe, err := os.OpenFile(bin+".pipe", os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer pipe.Close()
			script := `#!/bin/sh
if [ "$(cat "$1")" = retry ]; then echo retry; exit; fi
(printf x >&3; : > "$0.ready"; exec sleep 15) 3>"$0.pipe" >/dev/null &
while [ ! -f "$0.ready" ]; do sleep 0.01; done
`
			if mode == "cancel" {
				script += "wait\n"
			}
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := localTranscript(ctx, bin, []byte("clip"), "wav")
				done <- err
			}()
			// A FIFO can report EOF before the first writer connects.
			awaitRead := func(want int) {
				t.Helper()
				deadline := time.Now().Add(2 * time.Second)
				var b [1]byte
				for {
					n, err := syscall.Read(int(pipe.Fd()), b[:])
					if err == nil && n == want {
						return
					}
					if (err != nil && err != syscall.EAGAIN && err != syscall.EINTR) || time.Now().After(deadline) {
						t.Fatalf("child pipe read %d bytes, want %d: %v", n, want, err)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			awaitRead(1)
			if mode == "cancel" {
				cancel()
			}
			awaitRead(0)
			select {
			case err := <-done:
				if (err != nil) != (mode == "cancel") {
					t.Fatal("unexpected wrapper result", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("wrapper did not finish")
			}
			if text, err := localTranscript(t.Context(), bin, []byte("retry"), "wav"); err != nil || text != "retry\n" {
				t.Fatal("retry failed", text, err)
			}
		})
	}
}

func TestTranscriptSignalsBeforeWait(t *testing.T) {
	for _, mode := range []string{"exit", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd := exec.Command("true")
			if mode == "cancel" {
				cmd = exec.Command("sleep", "10")
			}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if mode == "cancel" {
				cancel()
			}
			signals := 0
			err := waitTranscript(ctx, cmd, func() error {
				signals++
				if cmd.ProcessState != nil {
					t.Error("signaled after reaping")
					return nil
				}
				return cmd.Process.Kill()
			})
			if signals != 1 || cmd.ProcessState == nil || (err != nil) != (mode == "cancel") {
				t.Fatal("unexpected cleanup", signals, cmd.ProcessState, err)
			}
		})
	}
}
