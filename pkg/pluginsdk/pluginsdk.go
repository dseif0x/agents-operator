// Package pluginsdk is a small client for agents-operator plugins
// (docs/PLUGINS.md): programs that send events from another service to the
// hub, where routines turn them into work for an agent.
//
//	c, ok := pluginsdk.FromEnv()   // AGENTS_OPERATOR_URL, AGENTS_OPERATOR_PLUGIN_TOKEN
//	if ok {
//		go c.Heartbeat(ctx, manifest) // registers now and every 10 minutes
//		err := c.Emit(ctx, pluginsdk.Event{Type: "mail.received", DedupeKey: id, Text: body})
//	}
//
// Without the two environment variables a plugin should run as whatever it
// is on its own.
package pluginsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Manifest is what a plugin registers.
type Manifest struct {
	Name        string      `json:"name"`
	Title       string      `json:"title,omitempty"`
	Description string      `json:"description,omitempty"`
	Version     string      `json:"version,omitempty"`
	Events      []EventType `json:"events"`
	MCP         *MCP        `json:"mcp,omitempty"`
}

// EventType is one kind of event the plugin sends; Example is one event,
// which the hub's routine dialog uses to suggest filters.
type EventType struct {
	Type        string `json:"type"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Example     *Event `json:"example,omitempty"`
}

// MCP is an MCP endpoint (streamable HTTP) the plugin offers to agents.
type MCP struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

// Event is one event. DedupeKey must be stable for the real-world thing:
// the hub drops a second event with the same key for 30 days.
type Event struct {
	Type       string         `json:"type"`
	DedupeKey  string         `json:"dedupe_key"`
	Subject    string         `json:"subject,omitempty"`
	Text       string         `json:"text,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
	OccurredAt *time.Time     `json:"occurred_at,omitempty"`
}

// Limits of the hub (longer subjects and texts are cut by Emit).
const (
	MaxSubject      = 200
	MaxText         = 64 << 10
	MaxEventsPerPut = 100
	// HeartbeatEvery is how often Heartbeat re-registers.
	HeartbeatEvery = 10 * time.Minute
)

// Client talks to the hub.
type Client struct {
	URL   string
	Token string
	HTTP  *http.Client
	// Retries is how often a network error or 5xx is retried (default 5,
	// with a backoff of 1, 2, 4, 8 and 16 s).
	Retries int
}

// FromEnv returns a client from AGENTS_OPERATOR_URL and
// AGENTS_OPERATOR_PLUGIN_TOKEN; ok is false when either is unset.
func FromEnv() (*Client, bool) {
	u, t := strings.TrimRight(os.Getenv("AGENTS_OPERATOR_URL"), "/"), os.Getenv("AGENTS_OPERATOR_PLUGIN_TOKEN")
	if u == "" || t == "" {
		return nil, false
	}
	return &Client{URL: u, Token: t}, true
}

// RejectedError is a 4xx answer: the hub refused the request for good
// (bad token, bad manifest or event). Retrying won't help.
type RejectedError struct {
	Status  int
	Message string
}

func (e *RejectedError) Error() string {
	return fmt.Sprintf("hub refused (%d): %s", e.Status, e.Message)
}

// Self is the hub's answer to a registration or GET /api/v1/plugin/self.
type Self struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Owner    string `json:"owner"`
	Routines int    `json:"routines"`
}

// Register sends the manifest.
func (c *Client) Register(ctx context.Context, m Manifest) (*Self, error) {
	var s Self
	return &s, c.do(ctx, http.MethodPut, "/api/v1/plugin/manifest", m, &s)
}

// SelfCheck checks the token and returns how many routines listen.
func (c *Client) SelfCheck(ctx context.Context) (*Self, error) {
	var s Self
	return &s, c.do(ctx, http.MethodGet, "/api/v1/plugin/self", nil, &s)
}

// Heartbeat registers m now and then every HeartbeatEvery until ctx ends;
// errors go to onErr (nil: ignored).
func (c *Client) Heartbeat(ctx context.Context, m Manifest, onErr func(error)) {
	t := time.NewTicker(HeartbeatEvery)
	defer t.Stop()
	for {
		if _, err := c.Register(ctx, m); err != nil && onErr != nil && ctx.Err() == nil {
			onErr(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Emit sends events (in batches of 100). A *RejectedError means the hub
// refused them for good; any other error means "send them again later".
func (c *Client) Emit(ctx context.Context, events ...Event) error {
	for i := 0; i < len(events); i += MaxEventsPerPut {
		batch := events[i:min(i+MaxEventsPerPut, len(events))]
		for j := range batch {
			if len(batch[j].Subject) > MaxSubject {
				batch[j].Subject = batch[j].Subject[:MaxSubject]
			}
			if len(batch[j].Text) > MaxText {
				batch[j].Text = batch[j].Text[:MaxText]
			}
		}
		if err := c.do(ctx, http.MethodPost, "/api/v1/plugin/events", map[string]any{"events": batch}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	retries := c.Retries
	if retries <= 0 {
		retries = 5
	}
	var last error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(1<<(attempt-1)) * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(req)
		if err != nil {
			last = err
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		switch {
		case resp.StatusCode >= 500:
			last = fmt.Errorf("hub answered %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
			continue
		case resp.StatusCode >= 400:
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(data, &e)
			return &RejectedError{Status: resp.StatusCode, Message: cmpOr(e.Error, strings.TrimSpace(string(data)))}
		}
		if out != nil && len(data) > 0 {
			if err := json.Unmarshal(data, out); err != nil {
				return err
			}
		}
		return nil
	}
	return last
}

// IsRejected reports whether err is a final refusal by the hub.
func IsRejected(err error) bool {
	var r *RejectedError
	return errors.As(err, &r)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
