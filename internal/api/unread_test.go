package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/dseif0x/agents-operator/internal/store"
)

func TestMarkSessionRead(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	id := e.newSession(t, "mine")
	if _, err := e.store.Sessions().SetUnread(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if resp, body := e.do(t, http.MethodGet, "/api/v1/sessions/"+id, nil, "hub.test"); resp.StatusCode != http.StatusOK || body["unread"] != true {
		t.Fatalf("get = %d %v", resp.StatusCode, body["unread"])
	}
	// A token restricted to the session is a program, not its owner looking.
	restricted, _ := e.newToken(t, "dashboard", id)
	if resp, _ := e.asToken(t, restricted, http.MethodPost, "/api/v1/sessions/"+id+"/read", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("restricted token = %d", resp.StatusCode)
	}
	if resp, body := e.do(t, http.MethodPost, "/api/v1/sessions/"+id+"/read", nil, "hub.test"); resp.StatusCode != http.StatusOK || body["unread"] != false {
		t.Fatalf("read = %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, http.MethodPost, "/api/v1/sessions/"+store.NewID()+"/read", nil, "hub.test"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing session = %d", resp.StatusCode)
	}
}
