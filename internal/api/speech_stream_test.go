package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/dseif0x/agents-operator/internal/config"
)

// streamService is a stand-in for the streaming speech-to-text service: it
// answers every piece of audio with a partial text and "end" with the final
// one, as the protocol asks, and keeps what the hub sent.
type streamService struct {
	srv *httptest.Server

	mu       sync.Mutex
	conns    int
	auth     string
	audio    []byte
	commands []string

	// What to do instead.
	mute bool // never answer "end"
	drop int  // cut the connection after this much audio
}

func newStreamService(t *testing.T) *streamService {
	t.Helper()
	f := &streamService{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.conns++
		f.auth = r.Header.Get("Authorization")
		f.mu.Unlock()
		if r.URL.Path != "/stream" {
			http.NotFound(w, r)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		c.SetReadLimit(1 << 20)
		ctx := r.Context()
		for {
			typ, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			f.mu.Lock()
			if typ == websocket.MessageBinary {
				f.audio = append(f.audio, data...)
			} else {
				f.commands = append(f.commands, string(data))
			}
			heard, mute, drop := len(f.audio), f.mute, f.drop
			f.mu.Unlock()
			if typ == websocket.MessageBinary {
				if drop > 0 && heard >= drop {
					return
				}
				_ = c.Write(ctx, websocket.MessageText, fmt.Appendf(nil, `{"type":"partial","text":"heard %d bytes"}`, heard))
				// Not text: nothing for the browser.
				_ = c.Write(ctx, websocket.MessageBinary, []byte("service internals"))
				continue
			}
			var m struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(data, &m)
			switch m.Type {
			case "end":
				if mute {
					continue
				}
				_ = c.Write(ctx, websocket.MessageText, fmt.Appendf(nil, `{"type":"final","text":"What is on the calendar today?","seconds":%.1f}`, float64(heard)/32000))
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			case "cancel":
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *streamService) behave(mute bool, drop int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mute, f.drop = mute, drop
}

func (f *streamService) got() (conns int, auth string, audio []byte, commands []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns, f.auth, bytes.Clone(f.audio), append([]string(nil), f.commands...)
}

// streamLog is what the hub logs. Unlike a recording's request, a stream
// may still be logging when the test looks.
type streamLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *streamLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *streamLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// streamEnv is a hub with live dictation on, pointed at f, logged in, and
// whatever the hub logs.
func streamEnv(t *testing.T, f *streamService) (*env, *streamLog) {
	t.Helper()
	e, _ := speechEnv(t, newSpeechService(t))
	logs := &streamLog{}
	e.api.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.api.Cfg.Speech.StreamURL = "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/stream"
	return e, logs
}

// dictate opens the stream as the UI does: a WebSocket with the login
// cookie. headers are name, value pairs on top.
func (e *env) dictate(t *testing.T, headers ...string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	h := http.Header{}
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.srv.URL, "http")+"/api/v1/speech/stream", &websocket.DialOptions{HTTPClient: e.client, HTTPHeader: h})
	if err == nil {
		t.Cleanup(func() { _ = c.CloseNow() })
	}
	return c, resp, err
}

// next reads one message of the stream as the UI gets it.
func next(t *testing.T, c *websocket.Conn) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, data, err := c.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var m map[string]any
	if typ != websocket.MessageText || json.Unmarshal(data, &m) != nil {
		t.Fatalf("read a frame that is not JSON text: %v %q", typ, data)
	}
	return m
}

// closeOf waits for the stream to end and says how; what is still on its
// way (a partial text) is read past.
func closeOf(c *websocket.Conn) (websocket.StatusCode, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, _, err := c.Read(ctx)
		var ce websocket.CloseError
		switch {
		case errors.As(err, &ce):
			return ce.Code, ce.Reason, nil
		case err != nil:
			return 0, "", err
		}
	}
}

func closed(t *testing.T, c *websocket.Conn) (websocket.StatusCode, string) {
	t.Helper()
	code, reason, err := closeOf(c)
	if err != nil {
		t.Fatalf("the stream ended without a close frame: %v", err)
	}
	return code, reason
}

func say(t *testing.T, c *websocket.Conn, typ websocket.MessageType, data []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Write(ctx, typ, data); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestSpeechStream(t *testing.T) {
	f := newStreamService(t)
	e, logs := streamEnv(t, f)

	c, _, err := e.dictate(t, "Origin", "http://hub.test")
	if err != nil {
		t.Fatal(err)
	}
	// Audio goes to the service as it is; its partial texts come back as
	// they are, each the whole utterance so far.
	pcm := bytes.Repeat([]byte{0x01, 0x80}, 640)
	say(t, c, websocket.MessageBinary, pcm)
	if m := next(t, c); m["type"] != "partial" || m["text"] != "heard 1280 bytes" {
		t.Fatalf("first partial = %v", m)
	}
	say(t, c, websocket.MessageBinary, pcm)
	if m := next(t, c); m["type"] != "partial" || m["text"] != "heard 2560 bytes" {
		t.Fatalf("second partial = %v", m)
	}
	// Only "end" and "cancel" are passed on, and as the hub writes them.
	say(t, c, websocket.MessageText, []byte(`{"type":"debug","dump":"/etc"}`))
	say(t, c, websocket.MessageText, []byte(`not JSON`))
	say(t, c, websocket.MessageText, []byte(`{"type":"end","language":"xx"}`))
	if m := next(t, c); m["type"] != "final" || m["text"] != "What is on the calendar today?" || m["seconds"] != 0.1 {
		t.Fatalf("final = %v", m)
	}
	if code, reason := closed(t, c); code != websocket.StatusNormalClosure || reason != "" {
		t.Fatalf("after the final text the stream closed with %d %q", code, reason)
	}
	conns, auth, audio, commands := f.got()
	if conns != 1 || !bytes.Equal(audio, append(bytes.Clone(pcm), pcm...)) || len(commands) != 1 || commands[0] != `{"type":"end"}` {
		t.Errorf("the service got %d connections, %d bytes, commands %q", conns, len(audio), commands)
	}
	// The key is for the service the recordings go to, and this is another.
	if auth != "" {
		t.Errorf("the key went to another host: %q", auth)
	}

	// Cancel: the service is told, and the stream ends.
	c, _, err = e.dictate(t)
	if err != nil {
		t.Fatal(err)
	}
	say(t, c, websocket.MessageBinary, pcm)
	say(t, c, websocket.MessageText, []byte(`{"type":"cancel"}`))
	if code, _ := closed(t, c); code != websocket.StatusNormalClosure {
		t.Fatalf("cancel closed with %d", code)
	}
	if _, _, _, commands := f.got(); len(commands) != 2 || commands[1] != `{"type":"cancel"}` {
		t.Errorf("after cancel the service has %q", commands)
	}

	// On the host of the recordings the stream gets the key.
	e.api.Cfg.Speech.URL = f.srv.URL + "/v1"
	c, _, err = e.dictate(t)
	if err != nil {
		t.Fatal(err)
	}
	say(t, c, websocket.MessageText, []byte(`{"type":"cancel"}`))
	closed(t, c)
	if _, auth, _, _ := f.got(); auth != "Bearer sk-speech-secret" {
		t.Errorf("on the same host the service got auth %q", auth)
	}

	// Nothing of a dictation is logged: not the text, not the key.
	if l := logs.String(); strings.Contains(l, "calendar") || strings.Contains(l, "heard") || strings.Contains(l, "sk-speech-secret") {
		t.Fatalf("the log has the text or the key: %s", l)
	}
	// The UI learns from the defaults that the feature is on.
	e.api.Sessions.Defaults.SpeechStream = true
	if _, list := e.do(t, http.MethodGet, "/api/v1/sessions", nil, "hub.test"); list["defaults"].(map[string]any)["speech_stream"] != true {
		t.Fatalf("defaults = %v", list["defaults"])
	}
}

func TestSpeechStreamRefused(t *testing.T) {
	f := newStreamService(t)
	e, logs := streamEnv(t, f)
	status := func(resp *http.Response, err error) int {
		t.Helper()
		if err == nil {
			t.Fatal("the stream opened")
		}
		if resp == nil {
			t.Fatalf("no answer: %v", err)
		}
		return resp.StatusCode
	}

	// Only with the login: not without it, and not with an API token, which
	// may not use the recordings either.
	anon := newEnvClient(e)
	if _, resp, err := anon.dictate(t); status(resp, err) != http.StatusUnauthorized {
		t.Errorf("not logged in = %d", resp.StatusCode)
	}
	all, _ := e.newToken(t, "script")
	one, _ := e.newToken(t, "dashboard", e.newSession(t, "mine"))
	for name, token := range map[string]string{"a token": all, "a token restricted to sessions": one} {
		if _, resp, err := anon.dictate(t, "Authorization", "Bearer "+token); status(resp, err) != http.StatusForbidden {
			t.Errorf("%s = %d", name, resp.StatusCode)
		}
	}
	if conns, _, _, _ := f.got(); conns != 0 {
		t.Fatalf("the service was called %d times without a login", conns)
	}
	// Another site's page does not get the socket, cookie or not.
	if _, resp, err := e.dictate(t, "Origin", "https://evil.example"); status(resp, err) != http.StatusForbidden {
		t.Errorf("another origin = %d", resp.StatusCode)
	}
	// Not a WebSocket: refused before the service is called.
	n, _, _, _ := f.got()
	if resp, _ := e.do(t, http.MethodGet, "/api/v1/speech/stream", nil, "hub.test"); resp.StatusCode != http.StatusUpgradeRequired {
		t.Errorf("a plain GET = %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, http.MethodPost, "/api/v1/speech/stream", nil, "hub.test"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", resp.StatusCode)
	}

	// A service that is not there, or has no WebSocket at that address: the
	// browser gets a status, on which the UI records instead.
	good := e.api.Cfg.Speech.StreamURL
	e.api.Cfg.Speech.StreamURL = strings.TrimSuffix(good, "/stream") + "/elsewhere"
	if _, resp, err := e.dictate(t); status(resp, err) != http.StatusBadGateway {
		t.Errorf("a service without the route = %d", resp.StatusCode)
	}
	gone := newStreamService(t)
	gone.srv.Close()
	e.api.Cfg.Speech.StreamURL = "ws" + strings.TrimPrefix(gone.srv.URL, "http") + "/stream"
	if _, resp, err := e.dictate(t); status(resp, err) != http.StatusBadGateway {
		t.Errorf("an unreachable service = %d", resp.StatusCode)
	}
	if l := logs.String(); !strings.Contains(l, "speech stream service unreachable") {
		t.Errorf("log = %s", l)
	}

	// Off: without a stream address, and without a service for recordings.
	n2, _, _, _ := f.got()
	for name, cfg := range map[string]config.Speech{
		"no stream address":         {URL: "http://whisper:8000/v1", Timeout: time.Second},
		"no service for recordings": {StreamURL: good, Timeout: time.Second},
	} {
		e.api.Cfg.Speech = cfg
		if _, resp, err := e.dictate(t); status(resp, err) != http.StatusNotFound {
			t.Errorf("%s = %d", name, resp.StatusCode)
		}
	}
	if conns, _, _, _ := f.got(); conns != n2 || n2 != n+1 {
		t.Errorf("the service was called %d times, then %d, then %d", n, n2, conns)
	}
	if _, list := e.do(t, http.MethodGet, "/api/v1/sessions", nil, "hub.test"); list["defaults"].(map[string]any)["speech_stream"] != false {
		t.Fatalf("defaults with the feature off = %v", list["defaults"])
	}
}

func TestSpeechStreamLimits(t *testing.T) {
	pcm := make([]byte, 1280)
	// Every limit on a hub of its own, set before its first dictation.
	hub := func(set func(e *env, f *streamService)) (*streamService, *websocket.Conn, *streamLog) {
		t.Helper()
		f := newStreamService(t)
		e, logs := streamEnv(t, f)
		set(e, f)
		c, _, err := e.dictate(t)
		if err != nil {
			t.Fatal(err)
		}
		return f, c, logs
	}

	// As much audio as a recording may hold, and no more.
	f, c, _ := hub(func(e *env, _ *streamService) { e.api.speechLimits.bytes = 3 * len(pcm) })
	for range 4 {
		say(t, c, websocket.MessageBinary, pcm)
	}
	if code, reason := closed(t, c); code != websocket.StatusMessageTooBig || reason != "a dictation is limited to 10 MiB of audio" {
		t.Errorf("too much audio closed with %d %q", code, reason)
	}
	if _, _, audio, _ := f.got(); len(audio) != 3*len(pcm) {
		t.Errorf("the service got %d bytes past a limit of %d", len(audio), 3*len(pcm))
	}
	// One frame is small.
	_, c, _ = hub(func(*env, *streamService) {})
	say(t, c, websocket.MessageBinary, make([]byte, maxSpeechFrame))
	if m := next(t, c); m["type"] != "partial" {
		t.Fatalf("a frame at the limit: %v", m)
	}
	say(t, c, websocket.MessageBinary, make([]byte, maxSpeechFrame+1))
	if code, _ := closed(t, c); code != websocket.StatusMessageTooBig {
		t.Errorf("a frame over the limit closed with %d", code)
	}

	// A page that stops sending is let go ...
	_, c, _ = hub(func(e *env, _ *streamService) { e.api.speechLimits.idle = 300 * time.Millisecond })
	say(t, c, websocket.MessageBinary, pcm)
	start := time.Now()
	if code, reason := closed(t, c); code != websocket.StatusPolicyViolation || reason != "no audio arrived" || time.Since(start) > 2*time.Second {
		t.Errorf("silence closed with %d %q after %s", code, reason, time.Since(start))
	}
	// ... and one that never stops is stopped.
	_, c, _ = hub(func(e *env, _ *streamService) { e.api.speechLimits.audio = 600 * time.Millisecond })
	start = time.Now()
	var (
		code   websocket.StatusCode
		reason string
		err    error
		done   = make(chan struct{})
	)
	go func() {
		code, reason, err = closeOf(c)
		close(done)
	}()
	for talking := true; talking; {
		select {
		case <-done:
			talking = false
		case <-time.After(20 * time.Millisecond):
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = c.Write(ctx, websocket.MessageBinary, pcm)
			cancel()
		}
	}
	if err != nil || code != websocket.StatusPolicyViolation || reason != "a dictation is limited to 5 minutes" || time.Since(start) < 500*time.Millisecond {
		t.Errorf("a dictation without an end closed with %d %q (%v) after %s", code, reason, err, time.Since(start))
	}

	// After "end" neither limit applies, but the service has to answer in
	// the time a recording has.
	_, c, logs := hub(func(e *env, f *streamService) {
		f.behave(true, 0)
		e.api.speechLimits = speechLimits{audio: 300 * time.Millisecond, idle: 300 * time.Millisecond}
		e.api.Cfg.Speech.Timeout = 700 * time.Millisecond
	})
	say(t, c, websocket.MessageBinary, pcm)
	say(t, c, websocket.MessageText, []byte(`{"type":"end"}`))
	start = time.Now()
	if code, reason := closed(t, c); code != websocket.StatusInternalError || reason != "the speech service did not answer in time" || time.Since(start) < 600*time.Millisecond {
		t.Errorf("a service without a final text closed with %d %q after %s", code, reason, time.Since(start))
	}
	if l := logs.String(); !strings.Contains(l, "speech stream service timed out") {
		t.Errorf("log = %s", l)
	}
	// A service that drops the connection: said so, without its words.
	_, c, logs = hub(func(_ *env, f *streamService) { f.behave(false, len(pcm)) })
	say(t, c, websocket.MessageBinary, pcm)
	if code, reason := closed(t, c); code != websocket.StatusInternalError || reason != "the speech service closed the stream" {
		t.Errorf("a dropped connection closed with %d %q", code, reason)
	}
	if l := logs.String(); !strings.Contains(l, "speech stream service closed the stream") {
		t.Errorf("log = %s", l)
	}
}
