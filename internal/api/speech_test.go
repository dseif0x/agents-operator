package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dseif0x/agents-operator/internal/auth"
	"github.com/dseif0x/agents-operator/internal/config"
)

// speechService is a stand-in for the speech-to-text service: it keeps what
// the hub sent and answers as told.
type speechService struct {
	srv *httptest.Server

	mu       sync.Mutex
	calls    int
	path     string
	auth     string
	model    string
	language string
	format   string
	fileName string
	fileType string
	audio    []byte
	length   int64

	// What to answer.
	status   int
	body     string
	delay    time.Duration
	redirect string
}

func newSpeechService(t *testing.T) *speechService {
	t.Helper()
	f := &speechService{status: http.StatusOK, body: `{"text":" What is on the calendar today? \n"}`}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls++
		f.path, f.auth, f.length = r.Method+" "+r.URL.Path, r.Header.Get("Authorization"), r.ContentLength
		if err := r.ParseMultipartForm(32 << 20); err == nil {
			f.model, f.language, f.format = r.FormValue("model"), r.FormValue("language"), r.FormValue("response_format")
			if fhs := r.MultipartForm.File["file"]; len(fhs) == 1 {
				f.fileName, f.fileType = fhs[0].Filename, fhs[0].Header.Get("Content-Type")
				if fh, err := fhs[0].Open(); err == nil {
					f.audio, _ = io.ReadAll(fh)
					_ = fh.Close()
				}
			}
		}
		status, body, delay, redirect := f.status, f.body, f.delay, f.redirect
		f.mu.Unlock()
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusFound)
			return
		}
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *speechService) answer(status int, body string, delay time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body, f.delay = status, body, delay
}

// speechEnv is a hub with speech input on, pointed at f, logged in, and
// whatever the hub logs.
func speechEnv(t *testing.T, f *speechService) (*env, *bytes.Buffer) {
	t.Helper()
	e := newEnv(t)
	logs := &bytes.Buffer{}
	e.api.Log = slog.New(slog.NewTextHandler(&syncWriter{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.api.Cfg.Speech = config.Speech{URL: f.srv.URL + "/v1", APIKey: "sk-speech-secret", Model: "whisper-1", Timeout: 5 * time.Second}
	e.login(t)
	return e, logs
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// record posts a recording as the UI does: the audio as the body, its type
// as the Content-Type.
func (e *env) record(t *testing.T, contentType string, audio []byte) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/speech/transcriptions", bytes.NewReader(audio))
	req.Host = "hub.test"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if e.csrf != "" {
		req.Header.Set(auth.CSRFHeader, e.csrf)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{"_raw": string(raw)}
	if ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); ct == "application/json" {
		_ = json.Unmarshal(raw, &out)
		out["_raw"] = string(raw)
	}
	return resp, out
}

func TestSpeechTranscribe(t *testing.T) {
	f := newSpeechService(t)
	e, logs := speechEnv(t, f)
	audio := []byte("\x1a\x45\xdf\xa3 not really opus, but nobody here decodes it")

	// What the browser records, as it names it: the service gets the audio
	// untouched, under a file name that fits the type.
	for contentType, want := range map[string][2]string{
		"audio/webm;codecs=opus":      {"recording.webm", "audio/webm"},
		"audio/webm":                  {"recording.webm", "audio/webm"},
		"audio/mp4":                   {"recording.mp4", "audio/mp4"},
		"audio/ogg; codecs=opus":      {"recording.ogg", "audio/ogg"},
		"AUDIO/WAV":                   {"recording.wav", "audio/wav"},
		"audio/mp4; codecs=mp4a.40.2": {"recording.mp4", "audio/mp4"},
	} {
		resp, out := e.record(t, contentType, audio)
		if resp.StatusCode != http.StatusOK || out["text"] != "What is on the calendar today?" || len(out) != 2 {
			t.Fatalf("%s = %d %v", contentType, resp.StatusCode, out)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: the answer may be cached: %v", contentType, resp.Header)
		}
		f.mu.Lock()
		if f.path != "POST /v1/audio/transcriptions" || f.auth != "Bearer sk-speech-secret" || f.model != "whisper-1" || f.language != "" || f.format != "json" ||
			f.fileName != want[0] || f.fileType != want[1] || !bytes.Equal(f.audio, audio) || f.length <= int64(len(audio)) {
			t.Errorf("%s: the service got %s auth=%q model=%q language=%q format=%q file=%q (%s), %d bytes, length %d",
				contentType, f.path, f.auth, f.model, f.language, f.format, f.fileName, f.fileType, len(f.audio), f.length)
		}
		f.mu.Unlock()
	}

	// A fixed language and another model are passed on; without a key no
	// Authorization header is sent; a trailing slash on the URL is fine.
	e.api.Cfg.Speech.Language, e.api.Cfg.Speech.Model, e.api.Cfg.Speech.APIKey = "de", "Systran/faster-whisper-small", ""
	e.api.Cfg.Speech.URL += "/"
	if resp, out := e.record(t, "audio/webm", audio); resp.StatusCode != http.StatusOK {
		t.Fatalf("with a language = %d %v", resp.StatusCode, out)
	}
	f.mu.Lock()
	if f.language != "de" || f.model != "Systran/faster-whisper-small" || f.auth != "" || f.path != "POST /v1/audio/transcriptions" {
		t.Errorf("the service got language=%q model=%q auth=%q path=%q", f.language, f.model, f.auth, f.path)
	}
	f.mu.Unlock()

	// Silence: an empty text is an answer, not an error.
	f.answer(http.StatusOK, `{"text":""}`, 0)
	if resp, out := e.record(t, "audio/webm", audio); resp.StatusCode != http.StatusOK || out["text"] != "" {
		t.Fatalf("empty text = %d %v", resp.StatusCode, out)
	}

	// Nothing of a recording is logged: not the audio, not the text.
	if l := logs.String(); strings.Contains(l, "calendar") || strings.Contains(l, "not really opus") || strings.Contains(l, "sk-speech-secret") {
		t.Fatalf("the log has the recording, the text or the key: %s", l)
	}
	// The UI learns from the defaults that the feature is on.
	e.api.Sessions.Defaults.Speech = true
	if _, list := e.do(t, http.MethodGet, "/api/v1/sessions", nil, "hub.test"); list["defaults"].(map[string]any)["speech"] != true {
		t.Fatalf("defaults = %v", list["defaults"])
	}
}

func TestSpeechRefused(t *testing.T) {
	f := newSpeechService(t)
	e, _ := speechEnv(t, f)
	audio := []byte("some audio")
	calls := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.calls
	}

	// Not a recording.
	for _, contentType := range []string{"", "application/json", "text/plain", "video/webm", "audio/", "audio/unknown", "multipart/form-data; boundary=x", "application/octet-stream"} {
		if resp, out := e.record(t, contentType, audio); resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Errorf("Content-Type %q = %d %v", contentType, resp.StatusCode, out)
		}
	}
	if resp, out := e.record(t, "audio/webm", nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty = %d %v", resp.StatusCode, out)
	}
	// Too large: exactly the limit passes, one byte more does not.
	if resp, out := e.record(t, "audio/webm", make([]byte, maxSpeechBytes+1)); resp.StatusCode != http.StatusRequestEntityTooLarge || !strings.Contains(out["error"].(string), "10 MiB") {
		t.Fatalf("too large = %d %v", resp.StatusCode, out)
	}
	if n := calls(); n != 0 {
		t.Fatalf("the service was called %d times for requests the hub refuses", n)
	}
	if resp, out := e.record(t, "audio/webm", make([]byte, maxSpeechBytes)); resp.StatusCode != http.StatusOK {
		t.Fatalf("at the limit = %d %v", resp.StatusCode, out)
	}

	// Only POST, and only with the login and its CSRF token.
	if resp, _ := e.do(t, http.MethodGet, "/api/v1/speech/transcriptions", nil, "hub.test"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d", resp.StatusCode)
	}
	n := calls()
	saved := e.csrf
	e.csrf = ""
	if resp, out := e.record(t, "audio/webm", audio); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("without the CSRF token = %d %v", resp.StatusCode, out)
	}
	e.csrf = saved
	anon := &env{srv: e.srv, api: e.api, store: e.store, client: &http.Client{Jar: &cookieJar{}}}
	if resp, out := anon.record(t, "audio/webm", audio); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("not logged in = %d %v", resp.StatusCode, out)
	}
	// Off: the route answers 404 and the service is never called.
	e.api.Cfg.Speech.URL = ""
	if resp, out := e.record(t, "audio/webm", audio); resp.StatusCode != http.StatusNotFound || out["error"] != "speech input is off" {
		t.Fatalf("off = %d %v", resp.StatusCode, out)
	}
	if calls() != n {
		t.Fatal("the service was called without a login, without the CSRF token or with the feature off")
	}
	if _, list := e.do(t, http.MethodGet, "/api/v1/sessions", nil, "hub.test"); list["defaults"].(map[string]any)["speech"] != false {
		t.Fatalf("defaults with the feature off = %v", list["defaults"])
	}
}

func TestSpeechServiceErrors(t *testing.T) {
	f := newSpeechService(t)
	e, logs := speechEnv(t, f)
	audio := []byte("some audio")
	leak := func(name string, out map[string]any) {
		t.Helper()
		raw := out["_raw"].(string)
		for _, secret := range []string{"sk-speech-secret", "upstream detail", "127.0.0.1", "/v1"} {
			if strings.Contains(raw, secret) {
				t.Errorf("%s: the answer gives away %q: %s", name, secret, raw)
			}
		}
	}

	// The service's status is passed on as a number, its words are not: an
	// error body may quote the request, the key included.
	for _, status := range []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusNotFound} {
		f.answer(status, `{"error":{"message":"upstream detail: bad key sk-speech-secret"}}`, 0)
		resp, out := e.record(t, "audio/webm", audio)
		if resp.StatusCode != http.StatusBadGateway || !strings.HasSuffix(out["error"].(string), fmt.Sprintf("answered %d", status)) {
			t.Errorf("service %d = %d %v", status, resp.StatusCode, out)
		}
		leak("an error status", out)
	}
	// A redirect is not followed: the recording goes where it was configured to go.
	elsewhere := newSpeechService(t)
	f.mu.Lock()
	f.redirect = elsewhere.srv.URL + "/v1/audio/transcriptions"
	f.mu.Unlock()
	if resp, out := e.record(t, "audio/webm", audio); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("redirect = %d %v", resp.StatusCode, out)
	}
	elsewhere.mu.Lock()
	if elsewhere.calls != 0 {
		t.Error("the hub followed the service's redirect")
	}
	elsewhere.mu.Unlock()

	// Answers that are not the transcription API's.
	g := newSpeechService(t)
	e.api.Cfg.Speech.URL = g.srv.URL + "/v1"
	for _, body := range []string{`upstream detail, not JSON`, `{"transcript":"upstream detail"}`, `{"text":null}`, `[]`, ``} {
		g.answer(http.StatusOK, body, 0)
		resp, out := e.record(t, "audio/webm", audio)
		if resp.StatusCode != http.StatusBadGateway {
			t.Errorf("answer %q = %d %v", body, resp.StatusCode, out)
		}
		leak("a strange answer", out)
	}
	// Too slow.
	e.api.Cfg.Speech.Timeout = 150 * time.Millisecond
	g.answer(http.StatusOK, `{"text":"late"}`, 2*time.Second)
	start := time.Now()
	resp, out := e.record(t, "audio/webm", audio)
	if resp.StatusCode != http.StatusGatewayTimeout || time.Since(start) > time.Second {
		t.Errorf("slow service = %d %v after %s", resp.StatusCode, out, time.Since(start))
	}
	leak("a timeout", out)
	// Gone.
	g.srv.Close()
	e.api.Cfg.Speech.Timeout = 5 * time.Second
	resp, out = e.record(t, "audio/webm", audio)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("unreachable service = %d %v", resp.StatusCode, out)
	}
	leak("an unreachable service", out)

	// The log says what went wrong, without the key or the service's words.
	if l := logs.String(); !strings.Contains(l, "speech service") || strings.Contains(l, "sk-speech-secret") || strings.Contains(l, "upstream detail") {
		t.Fatalf("log = %s", l)
	}
}

// A transcription may take longer than the upload is allowed to: the limit
// on the upload does not end the request while the service works.
func TestSpeechSlowServiceAfterUpload(t *testing.T) {
	f := newSpeechService(t)
	e, _ := speechEnv(t, f)
	old := speechUploadTimeout
	speechUploadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { speechUploadTimeout = old })
	f.answer(http.StatusOK, `{"text":"took a while"}`, 600*time.Millisecond)
	if resp, out := e.record(t, "audio/webm", []byte("some audio")); resp.StatusCode != http.StatusOK || out["text"] != "took a while" {
		t.Fatalf("slow transcription = %d %v", resp.StatusCode, out)
	}
}

// An upload that stalls is given up on, instead of holding the request (and
// what arrived of the recording) for as long as the browser likes.
func TestSpeechStalledUpload(t *testing.T) {
	f := newSpeechService(t)
	e, _ := speechEnv(t, f)
	old := speechUploadTimeout
	speechUploadTimeout = 150 * time.Millisecond
	t.Cleanup(func() { speechUploadTimeout = old })

	conn, err := net.Dial("tcp", strings.TrimPrefix(e.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var cookies []string
	for _, c := range e.client.Jar.Cookies(nil) {
		cookies = append(cookies, c.Name+"="+c.Value)
	}
	// The head of a request for 1000 bytes, and ten of them.
	_, _ = fmt.Fprintf(conn, "POST /api/v1/speech/transcriptions HTTP/1.1\r\nHost: hub.test\r\nContent-Type: audio/webm\r\nContent-Length: 1000\r\nCookie: %s\r\n%s: %s\r\n\r\n0123456789",
		strings.Join(cookies, "; "), auth.CSRFHeader, e.csrf)
	start := time.Now()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no answer to a stalled upload after %s: %v", time.Since(start), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || time.Since(start) > 2*time.Second {
		t.Fatalf("stalled upload = %d after %s", resp.StatusCode, time.Since(start))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls != 0 {
		t.Fatal("half a recording was sent to the service")
	}
}
