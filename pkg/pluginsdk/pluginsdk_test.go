package pluginsdk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestClient(t *testing.T) {
	var fails atomic.Int32
	fails.Store(1)
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unknown plugin token"}`))
			return
		}
		switch r.URL.Path {
		case "/api/v1/plugin/manifest":
			_, _ = w.Write([]byte(`{"id":"p1","name":"x","owner":"alice"}`))
		case "/api/v1/plugin/events":
			if fails.Add(-1) >= 0 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var body struct {
				Events []map[string]any `json:"events"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			got = append(got, body.Events...)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":1}`))
		}
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, Token: "tok", Retries: 2}
	self, err := c.Register(context.Background(), Manifest{Name: "x", Events: []EventType{{Type: "e"}}})
	if err != nil || self.ID != "p1" || self.Owner != "alice" {
		t.Fatalf("register = %+v %v", self, err)
	}
	// The first try gets a 503, the retry goes through.
	if err := c.Emit(context.Background(), Event{Type: "e", DedupeKey: "k", Text: string(make([]byte, MaxText+10))}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0]["text"].(string)) != MaxText {
		t.Fatalf("got %d events", len(got))
	}
	bad := &Client{URL: srv.URL, Token: "nope"}
	if err := bad.Emit(context.Background(), Event{Type: "e", DedupeKey: "k"}); !IsRejected(err) {
		t.Fatalf("bad token err = %v", err)
	}
}
