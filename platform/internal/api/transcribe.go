package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/mfittko/market-signals/platform/internal/settings"
)

var audioExtensions = map[string]string{
	"audio/webm": "webm", "audio/ogg": "ogg", "audio/flac": "flac",
	"audio/wav": "wav", "audio/x-wav": "wav", "audio/mpeg": "mp3", "audio/mp3": "mp3",
	"audio/mp4": "m4a", "audio/m4a": "m4a", "audio/x-m4a": "m4a", "audio/aac": "m4a",
}

func (s *Server) transcribe(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, message string) {
		writeJSON(w, status, map[string]any{"ok": false, "error": message})
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	ext := audioExtensions[media]
	if err != nil || ext == "" || len(r.Header.Values("Content-Type")) != 1 {
		refuse(415, "Unsupported audio type.")
		return
	}
	audio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 25<<20))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		refuse(413, "Recording exceeds 25 MiB. Try a shorter recording.")
		return
	}
	if err != nil || len(audio) == 0 {
		refuse(400, "Could not read the recording.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	snap, err := settings.Load(ctx, s.st.DB)
	if err != nil {
		s.fail500(w, err)
		return
	}
	mode, _ := snap.Values["sttMode"].(string)
	key, _ := snap.Values["sttOpenaiKey"].(string)
	key = strings.TrimSpace(key)
	model, _ := snap.Values["sttModel"].(string)
	var text string
	if mode == "local" || (mode == "" && key == "") {
		if !filepath.IsAbs(s.cfg.STTBin) {
			refuse(400, "Configure an absolute MS_STT_BIN path for local transcription or select OpenAI with a dedicated key.")
			return
		}
		text, err = localTranscript(ctx, s.cfg.STTBin, audio, ext)
	} else {
		if mode != "" && mode != "openai" || key == "" {
			refuse(400, "Configure OpenAI transcription with a dedicated key.")
			return
		}
		text, err = s.openAITranscript(ctx, key, model, audio, media, ext)
	}
	// Neither diagnostics nor an echoed credential should reach the console.
	if err != nil || (key != "" && strings.Contains(text, key)) {
		refuse(502, "Transcription failed. Check the speech settings and retry.")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "text": strings.TrimSpace(text)})
}

const transcriptLimit = 8 << 20

func localTranscript(ctx context.Context, bin string, audio []byte, ext string) (string, error) {
	file, err := os.CreateTemp("", "recording-*."+ext)
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(audio)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	cmd := exec.Command(bin, file.Name())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	var out transcriptBuffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return "", err
	}
	err = waitTranscript(ctx, cmd, func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	})
	return string(out), err
}

func waitTranscript(ctx context.Context, cmd *exec.Cmd, killGroup func() error) error {
	// Keep the leader unreaped so its group ID cannot be reused during cleanup.
	var once sync.Once
	var killErr error
	kill := func() { once.Do(func() { killErr = killGroup() }) }
	stop := context.AfterFunc(ctx, kill)
	defer stop()
	const pPID = 1      // P_PID on Darwin and Linux
	var info [32]uint64 // aligned storage for siginfo_t
	var waitErr error
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(cmd.Process.Pid),
			uintptr(unsafe.Pointer(&info)), syscall.WEXITED|syscall.WNOWAIT, 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		if errno == syscall.ECHILD {
			// Ownership was lost. Suppress any pending cancellation signal.
			once.Do(func() {})
		}
		if errno != 0 {
			waitErr = os.NewSyscallError("waitid", errno)
		}
		break
	}
	// Once also waits for an in-flight cancellation before Wait reaps.
	kill()
	// Darwin reports EPERM when the only group member is the exited leader.
	if errors.Is(killErr, syscall.ESRCH) || (runtime.GOOS == "darwin" && waitErr == nil && ctx.Err() == nil && errors.Is(killErr, syscall.EPERM)) {
		killErr = nil
	}
	return errors.Join(waitErr, killErr, cmd.Wait(), ctx.Err())
}

type transcriptBuffer []byte

func (b *transcriptBuffer) Write(p []byte) (int, error) {
	if len(*b)+len(p) > transcriptLimit {
		return 0, errors.New("transcript too large")
	}
	*b = append(*b, p...)
	return len(p), nil
}

func (s *Server) openAITranscript(ctx context.Context, key, model string, audio []byte, media, ext string) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {multipart.FileContentDisposition("file", "audio."+ext)},
		"Content-Type":        {media},
	})
	if err != nil {
		return "", err
	}
	if _, err := file.Write(audio); err != nil {
		return "", err
	}
	if model == "" {
		model = "gpt-4o-mini-transcribe"
	}
	if err := form.WriteField("model", model); err != nil {
		return "", err
	}
	if err := form.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.openai.com/v1/audio/transcriptions", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", form.FormDataContentType())
	client := http.Client{
		Transport:     s.sttTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errors.New("transcription request failed")
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, transcriptLimit+1))
	if err != nil {
		return "", err
	}
	var result struct{ Text *string }
	if len(data) > transcriptLimit || json.Unmarshal(data, &result) != nil || result.Text == nil {
		return "", errors.New("invalid transcription response")
	}
	return *result.Text, nil
}
