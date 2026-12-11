package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func (e *env) pluginDo(t *testing.T, method, path, token string, body any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(b))
	// The hub's in-cluster name, which is not an allowed host for the UI.
	req.Host = "agents-operator.agents-operator.svc"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func TestPluginAPI(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	resp, created := e.do(t, http.MethodPost, "/api/v1/plugins", map[string]string{"name": "Mail"}, "hub.test")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d %v", resp.StatusCode, created)
	}
	token, _ := created["token"].(string)
	id, _ := created["id"].(string)
	if token == "" || id == "" {
		t.Fatalf("created = %v", created)
	}

	if code, _ := e.pluginDo(t, http.MethodGet, "/api/v1/plugin/self", "wrong", nil); code != http.StatusUnauthorized {
		t.Fatalf("bad token = %d", code)
	}
	manifest := map[string]any{"name": "mail", "title": "Mail", "events": []map[string]any{{"type": "mail.received"}}, "future_field": true}
	if code, body := e.pluginDo(t, http.MethodPut, "/api/v1/plugin/manifest", token, manifest); code != http.StatusOK || body["id"] != id || body["owner"] != "admin" {
		t.Fatalf("manifest = %d %v", code, body)
	}
	// One event, then a batch with a duplicate.
	ev := map[string]any{"type": "mail.received", "dedupe_key": "m1", "subject": "Hi", "text": "hello", "data": map[string]any{"from": "a@x"}}
	if code, body := e.pluginDo(t, http.MethodPost, "/api/v1/plugin/events", token, ev); code != http.StatusAccepted || body["accepted"] != float64(1) {
		t.Fatalf("event = %d %v", code, body)
	}
	batch := map[string]any{"events": []any{ev, map[string]any{"type": "mail.received", "dedupe_key": "m2"}}}
	if code, body := e.pluginDo(t, http.MethodPost, "/api/v1/plugin/events", token, batch); code != http.StatusAccepted || body["accepted"] != float64(1) || body["duplicates"] != float64(1) {
		t.Fatalf("batch = %d %v", code, body)
	}
	if code, body := e.pluginDo(t, http.MethodPost, "/api/v1/plugin/events", token, map[string]any{"type": "other", "dedupe_key": "x"}); code != http.StatusBadRequest {
		t.Fatalf("unknown type = %d %v", code, body)
	}
	// The owner sees it registered, with its events.
	resp, got := e.do(t, http.MethodGet, "/api/v1/plugins/"+id, nil, "hub.test")
	if resp.StatusCode != http.StatusOK || got["registered"] != true || got["online"] != true || got["title"] != "Mail" {
		t.Fatalf("get = %d %v", resp.StatusCode, got)
	}
	if _, evs := e.do(t, http.MethodGet, "/api/v1/plugins/"+id+"/events", nil, "hub.test"); len(evs["events"].([]any)) != 2 {
		t.Fatalf("events = %v", evs)
	}
	// A new token: the old one stops working.
	resp, rot := e.do(t, http.MethodPost, "/api/v1/plugins/"+id+"/token", nil, "hub.test")
	if resp.StatusCode != http.StatusOK || rot["token"] == "" || rot["token"] == token {
		t.Fatalf("rotate = %d %v", resp.StatusCode, rot)
	}
	if code, _ := e.pluginDo(t, http.MethodGet, "/api/v1/plugin/self", token, nil); code != http.StatusUnauthorized {
		t.Fatalf("old token = %d", code)
	}
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/plugins/"+id, nil, "hub.test"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
}
