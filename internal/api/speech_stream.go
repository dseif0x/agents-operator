package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// ---- live dictation ----
//
// With a streaming speech-to-text service configured (speech.streamUrl) the
// microphone button does not wait for the end of a recording: the browser
// sends what it hears while it hears it, and the words appear in the field
// as they are recognised. The hub is a pipe between the two WebSockets, for
// the reasons the recordings go through it (speech.go), and keeps as little:
// frames pass through its memory one at a time, nothing is written to disk,
// and neither audio nor text is logged.
//
// What goes through the pipe (docs/OPERATIONS.md, "Live dictation"):
//
//	browser -> service  binary frames: PCM, 16-bit little-endian, mono, 16 kHz
//	                    {"type":"end"}     no more audio; the final text, please
//	                    {"type":"cancel"}  throw it away
//	service -> browser  {"type":"partial","text":"..."}  the utterance so far
//	                    {"type":"final","text":"..."}    the text, after "end"
//	                    {"type":"error","text":"..."}    it gave up
//
// The hub reads the browser's text frames, since "end" and "cancel" are all
// it passes on, and none of the service's.

const (
	// maxSpeechFrame bounds one message of the browser: two seconds of
	// audio, where the UI sends a few hundredths at a time.
	maxSpeechFrame = 64 << 10
	// speechStreamDial is how long the service has to take the connection.
	speechStreamDial = 10 * time.Second
)

// speechLimits are the limits of one dictation. A zero value is the
// default; tests shorten them.
type speechLimits struct {
	// audio is how long audio may be sent: the five minutes at which the UI
	// ends a dictation by itself, and a little for it to do so.
	audio time.Duration
	// idle is how long the browser may send nothing. A microphone that is
	// on sends silence too, so this is a page that is gone without saying
	// so.
	idle time.Duration
	// bytes is how much audio is passed on: what the time above comes to at
	// 16 kHz, and as much as one recording may hold.
	bytes int
}

func (l speechLimits) orDefaults() speechLimits {
	return speechLimits{
		audio: cmp.Or(l.audio, 310*time.Second),
		idle:  cmp.Or(l.idle, 30*time.Second),
		bytes: cmp.Or(l.bytes, maxSpeechBytes),
	}
}

// speechFrame is one message read from either side, or the error that
// ended the reading.
type speechFrame struct {
	typ  websocket.MessageType
	data []byte
	err  error
}

// speechFrames reads c until it fails or ctx ends. The reads have no
// deadline of their own (one that ran out would cut the connection before
// the hub could say why); the limits are timers in speechStream.
func speechFrames(ctx context.Context, c *websocket.Conn) <-chan speechFrame {
	ch := make(chan speechFrame)
	go func() {
		for {
			typ, data, err := c.Read(ctx)
			select {
			case ch <- speechFrame{typ, data, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return ch
}

func speechWrite(ctx context.Context, c *websocket.Conn, typ websocket.MessageType, data []byte) error {
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return c.Write(wctx, typ, data)
}

// speechStream is the WebSocket of a live dictation: it connects to the
// streaming service and passes frames between it and the browser until one
// of them is done or a limit is reached.
func (s *Server) speechStream(w http.ResponseWriter, r *http.Request) {
	cfg := s.Cfg.Speech
	if !cfg.StreamEnabled() {
		writeErr(w, http.StatusNotFound, "live dictation is off")
		return
	}
	// Nothing but a WebSocket has the service called.
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeErr(w, http.StatusUpgradeRequired, "this route is a WebSocket")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// The service first: a browser whose socket opens has a service behind
	// it, and one that gets an error here records instead.
	header := http.Header{}
	if key := cfg.StreamKey(); key != "" {
		header.Set("Authorization", "Bearer "+key)
	}
	dctx, dcancel := context.WithTimeout(ctx, speechStreamDial)
	up, _, err := websocket.Dial(dctx, cfg.StreamURL, &websocket.DialOptions{ //nolint:bodyclose // handshake response body is owned by coder/websocket
		HTTPClient:      speechClient, // follows no redirect
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionDisabled,
	})
	dcancel()
	if err != nil {
		if r.Context().Err() == nil {
			s.Log.Warn("speech stream service unreachable", "err", err)
			writeErr(w, http.StatusBadGateway, "the speech service cannot be reached")
		}
		return
	}
	defer up.CloseNow()
	up.SetReadLimit(maxSpeechAnswer)

	// The Origin is checked against the hub's hosts, as for the terminal:
	// with the login cookie that is what keeps another site's page out.
	bc, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:  s.Cfg.AllowedHosts,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		s.Log.Warn("speech stream: browser websocket accept failed", "err", err)
		return
	}
	defer bc.CloseNow()
	bc.SetReadLimit(maxSpeechFrame)

	// end tells the browser why, then lets the service go.
	end := func(code websocket.StatusCode, reason string) {
		_ = bc.Close(code, reason)
		_ = up.Close(websocket.StatusNormalClosure, "")
	}
	fromBrowser, fromService := speechFrames(ctx, bc), speechFrames(ctx, up)
	lim := s.speechLimits.orDefaults()
	limit, idle := time.NewTimer(lim.audio), time.NewTimer(lim.idle)
	defer limit.Stop()
	defer idle.Stop()
	// Set once the browser said "end": from then on the service has the
	// time a recording has to be transcribed in, and audio is not taken.
	var final <-chan time.Time
	total := 0
	for {
		select {
		case f := <-fromBrowser:
			if f.err != nil {
				// The page is gone, or sent a frame over the limit (which
				// the read already answered).
				return
			}
			if f.typ == websocket.MessageBinary {
				if final != nil {
					continue
				}
				if total += len(f.data); total > lim.bytes {
					end(websocket.StatusMessageTooBig, fmt.Sprintf("a dictation is limited to %d MiB of audio", maxSpeechBytes>>20))
					return
				}
				idle.Reset(lim.idle)
				if err := speechWrite(ctx, up, websocket.MessageBinary, f.data); err != nil {
					s.Log.Warn("speech stream service stopped taking audio")
					end(websocket.StatusInternalError, "the speech service closed the stream")
					return
				}
				continue
			}
			var m struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(f.data, &m) != nil {
				continue
			}
			switch m.Type {
			case "end":
				if final != nil {
					continue
				}
				limit.Stop()
				idle.Stop()
				final = time.After(cmp.Or(cfg.Timeout, time.Minute))
				if err := speechWrite(ctx, up, websocket.MessageText, []byte(`{"type":"end"}`)); err != nil {
					s.Log.Warn("speech stream service stopped taking audio")
					end(websocket.StatusInternalError, "the speech service closed the stream")
					return
				}
			case "cancel":
				_ = speechWrite(ctx, up, websocket.MessageText, []byte(`{"type":"cancel"}`))
				end(websocket.StatusNormalClosure, "")
				return
			}
		case f := <-fromService:
			if f.err != nil {
				// It closes when it is done; anything else is a failure,
				// told without its words.
				switch websocket.CloseStatus(f.err) {
				case websocket.StatusNormalClosure, websocket.StatusGoingAway:
					end(websocket.StatusNormalClosure, "")
				default:
					if ctx.Err() == nil {
						s.Log.Warn("speech stream service closed the stream", "code", int(websocket.CloseStatus(f.err)))
					}
					end(websocket.StatusInternalError, "the speech service closed the stream")
				}
				return
			}
			if f.typ != websocket.MessageText {
				continue
			}
			if err := speechWrite(ctx, bc, websocket.MessageText, f.data); err != nil {
				return
			}
		case <-limit.C:
			end(websocket.StatusPolicyViolation, "a dictation is limited to 5 minutes")
			return
		case <-idle.C:
			end(websocket.StatusPolicyViolation, "no audio arrived")
			return
		case <-final:
			s.Log.Warn("speech stream service timed out", "after", cmp.Or(cfg.Timeout, time.Minute).String())
			end(websocket.StatusInternalError, "the speech service did not answer in time")
			return
		case <-ctx.Done():
			return
		}
	}
}
