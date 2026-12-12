package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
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
	return f(r), nil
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
	calls := 0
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
		if err != nil || string(data) != clip || header.Filename != "audio.wav" || r.FormValue("model") != "gpt-4o-mini-transcribe" {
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
if [ -f "$0.retry" ]; then echo retry; exit; fi
: > "$0.retry"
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
			if text, err := localTranscript(t.Context(), bin, []byte("clip"), "wav"); err != nil || text != "retry\n" {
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
