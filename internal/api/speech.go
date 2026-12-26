package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"
)

// ---- speech input ----
//
// The composer's microphone button records in the browser and posts the
// recording here; the hub hands it to the configured speech-to-text service
// and answers with the text. It goes through the hub because the UI may
// only connect to its own origin (the Content-Security-Policy), the service
// usually sits in a private network next to the hub, and its API key must
// not reach the browser.
//
// A recording is held in memory for the length of the request and nowhere
// else: nothing is written to disk, and neither the audio nor the text is
// logged or stored.

func (s *Server) speechRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/speech/transcriptions", s.transcribe)
	mux.HandleFunc("GET /api/v1/speech/stream", s.speechStream)
}

const (
	// maxSpeechBytes is the largest recording the hub takes: minutes of
	// speech in any codec a browser records with.
	maxSpeechBytes = 10 << 20
	// maxSpeechAnswer bounds what the hub reads of the service's answer.
	maxSpeechAnswer = 1 << 20
)

// speechUploadTimeout is how long the browser has to send a recording.
// Tests shorten it.
var speechUploadTimeout = 30 * time.Second

// speechFiles maps the audio types browsers record (and a few a script
// might send) to the file name the service gets: transcription servers pick
// the decoder by the extension.
var speechFiles = map[string]string{
	"audio/webm":  "recording.webm",
	"audio/ogg":   "recording.ogg",
	"audio/mp4":   "recording.mp4",
	"audio/m4a":   "recording.m4a",
	"audio/x-m4a": "recording.m4a",
	"audio/mpeg":  "recording.mp3",
	"audio/wav":   "recording.wav",
	"audio/x-wav": "recording.wav",
	"audio/wave":  "recording.wav",
	"audio/flac":  "recording.flac",
}

// speechClient talks to the speech service. It follows no redirects: the
// recording and the key go to the configured address or nowhere.
var speechClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// transcribe takes a recording as the request body, with its audio type as
// the Content-Type, and answers {"text": "..."}.
func (s *Server) transcribe(w http.ResponseWriter, r *http.Request) {
	cfg := s.Cfg.Speech
	if !cfg.Enabled() {
		writeErr(w, http.StatusNotFound, "speech input is off")
		return
	}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	name, ok := speechFiles[ct]
	if !ok {
		writeErr(w, http.StatusUnsupportedMediaType, "not an audio recording")
		return
	}
	// An upload that stalls does not hold the request open for ever. The
	// deadline is for the upload alone: net/http lifts it once the body has
	// been read to its end, so it does not cut a long transcription short,
	// and after a stalled upload it is what lets the answer go out without
	// waiting for the rest of the body.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(speechUploadTimeout))
	audio, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSpeechBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("a recording is limited to %d MiB", maxSpeechBytes>>20))
		return
	case err != nil:
		writeErr(w, http.StatusBadRequest, "the recording did not arrive")
		return
	case len(audio) == 0:
		writeErr(w, http.StatusBadRequest, "an empty recording")
		return
	}

	// The multipart body the transcription API expects, around the audio
	// rather than as a copy of it.
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	_ = mw.WriteField("model", cfg.Model)
	if cfg.Language != "" {
		_ = mw.WriteField("language", cfg.Language)
	}
	_ = mw.WriteField("response_format", "json")
	part := textproto.MIMEHeader{}
	part.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": name}))
	part.Set("Content-Type", ct)
	_, _ = mw.CreatePart(part)
	tail := "\r\n--" + mw.Boundary() + "--\r\n"

	timeout := cmp.Or(cfg.Timeout, time.Minute)
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.URL, "/")+"/audio/transcriptions",
		io.MultiReader(bytes.NewReader(head.Bytes()), bytes.NewReader(audio), strings.NewReader(tail)))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	req.ContentLength = int64(head.Len() + len(audio) + len(tail))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := speechClient.Do(req)
	if err != nil {
		// The owner hears that it failed, the log why. Neither has the
		// recording, and the error of a request never has its headers.
		switch {
		case r.Context().Err() != nil:
			return // the browser went away
		case errors.Is(err, context.DeadlineExceeded):
			s.Log.Warn("speech service timed out", "after", timeout.String())
			writeErr(w, http.StatusGatewayTimeout, "the speech service did not answer in time")
		default:
			s.Log.Warn("speech service unreachable", "err", err)
			writeErr(w, http.StatusBadGateway, "the speech service cannot be reached")
		}
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// Its status, not its words: an error body may quote the request.
		s.Log.Warn("speech service refused a recording", "status", resp.StatusCode)
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("the speech service answered %d", resp.StatusCode))
		return
	}
	var out struct {
		Text *string `json:"text"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSpeechAnswer)).Decode(&out); err != nil || out.Text == nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			s.Log.Warn("speech service timed out", "after", timeout.String())
			writeErr(w, http.StatusGatewayTimeout, "the speech service did not answer in time")
			return
		}
		s.Log.Warn("speech service sent no text", "status", resp.StatusCode)
		writeErr(w, http.StatusBadGateway, "the speech service sent an answer without text")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": strings.TrimSpace(*out.Text)})
}
