package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestKeepAliver(t *testing.T) {
	var kept []string
	answer := "keepalive: kept "
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/model/info":
			_, _ = io.WriteString(w, `{"data":[
				{"model_name":"local-a","model_info":{"keepalive":true}},
				{"model_name":"cloud-b","model_info":{}}]}`)
		case "/v1/chat/completions":
			var body struct {
				Model     string `json:"model"`
				KeepAlive bool   `json:"keepalive"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !body.KeepAlive {
				t.Errorf("a request without keepalive: %+v", body)
			}
			kept = append(kept, body.Model)
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": answer + body.Model}}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	env := []string{
		`AGENTS_OPERATOR_AI_ACCOUNTS=[{"name":"LiteLLM","kind":"openai_compatible","base_url":"` + srv.URL + `/v1","key_env":"AGENTS_OPERATOR_KEY_LITELLM"},
			{"name":"Anthropic","kind":"anthropic_api_key","key_env":"AGENTS_OPERATOR_KEY_ANTHROPIC"}]`,
		"AGENTS_OPERATOR_KEY_LITELLM=sk-1",
		"AGENTS_OPERATOR_KEY_ANTHROPIC=sk-2",
	}
	k := newKeepAliver(env, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if k == nil || len(k.accounts) != 1 {
		t.Fatalf("accounts: %+v", k)
	}
	ctx := context.Background()
	k.Keep(ctx, "litellm/local-a") // OpenCode's name
	k.Keep(ctx, "local-a")
	k.Keep(ctx, "litellm/cloud-b") // takes no keep-alives
	k.Keep(ctx, "claude-opus-5-5")
	if len(kept) != 2 || kept[0] != "local-a" || kept[1] != "local-a" {
		t.Fatalf("kept %v", kept)
	}
	// A server that answers like the model gets no more.
	answer = "Hello! "
	k.Keep(ctx, "local-a")
	k.Keep(ctx, "local-a")
	if len(kept) != 3 {
		t.Fatalf("kept %v after a real answer", kept)
	}
	if newKeepAliver([]string{"AGENTS_OPERATOR_AI_ACCOUNTS=[]"}, nil) != nil {
		t.Fatal("a keep-aliver without accounts")
	}
}
