package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/store"
)

// keepAliver keeps the session's model running at its server while a turn
// goes on.
//
// A server that runs models on demand (llama-swap behind a LiteLLM proxy)
// stops a model some minutes after its last request. During a turn the
// requests pause for as long as a tool runs, so the model was stopped there
// and the next request waited for it to start and to read the whole
// conversation again.
//
// A model takes keep-alives when the proxy's GET <base>/model/info lists it
// with model_info.keepalive: true. For such a model the runner sends, about
// once a minute during a turn,
//
//	POST <base>/chat/completions {"model": "...", "keepalive": true, ...}
//
// which the proxy answers itself with a text starting with "keepalive:",
// without calling the model (it only tells the model's server that the model
// is still in use; a model that is not running stays stopped). A server
// that answers anything else took it for a real request and gets no more.
type keepAliver struct {
	Log    *slog.Logger
	Client *http.Client

	mu       sync.Mutex
	accounts []*keepAccount
}

type keepAccount struct {
	name, base, key string
	models          map[string]bool // those taking keep-alives
	checked         time.Time       // when models was read
	off             bool
}

// keepModelsFor is how long an account's list of models is used.
const keepModelsFor = 10 * time.Minute

// newKeepAliver reads the session's AI accounts that have a base URL of
// their own; nil when there is none.
func newKeepAliver(env []string, log *slog.Logger) *keepAliver {
	var accounts []runner.AIAccount
	if v := envValue(env, runner.EnvAIAccounts); v != "" {
		if err := json.Unmarshal([]byte(v), &accounts); err != nil {
			return nil
		}
	}
	k := &keepAliver{Log: log, Client: &http.Client{Timeout: 15 * time.Second}}
	for _, a := range accounts {
		key := envValue(env, a.KeyEnv)
		if key == "" || a.BaseURL == "" || !strings.HasPrefix(a.KeyEnv, runner.EnvAIKeyPrefix) {
			continue
		}
		base := strings.TrimRight(a.BaseURL, "/")
		switch a.Kind {
		case store.AcctOpenAICompatible:
		case store.AcctAnthropicAPIKey:
			// Claude Code's base URL, without /v1.
			base = strings.TrimSuffix(base, "/v1") + "/v1"
		default:
			continue
		}
		k.accounts = append(k.accounts, &keepAccount{name: a.Name, base: base, key: key})
	}
	if len(k.accounts) == 0 {
		return nil
	}
	return k
}

// Keep tells the server of model, as the agent CLI names it ("nemochonk-nano",
// or OpenCode's "provider/nemochonk-nano"), that the model is still in use.
func (k *keepAliver) Keep(ctx context.Context, model string) {
	names := []string{model}
	if _, rest, ok := strings.Cut(model, "/"); ok && rest != "" {
		names = append(names, rest)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, a := range k.accounts {
		if a.off {
			continue
		}
		if time.Since(a.checked) > keepModelsFor {
			a.models, a.checked = k.models(ctx, a), time.Now()
		}
		for _, name := range names {
			if a.models[name] {
				k.send(ctx, a, name)
				return
			}
		}
	}
}

func (k *keepAliver) do(ctx context.Context, a *keepAccount, method, path string, body []byte) ([]byte, int) {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := k.Client.Do(req)
	if err != nil {
		return nil, 0
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return b, resp.StatusCode
}

// models are the account's models that take keep-alives.
func (k *keepAliver) models(ctx context.Context, a *keepAccount) map[string]bool {
	b, status := k.do(ctx, a, http.MethodGet, "/model/info", nil)
	var list struct {
		Data []struct {
			Name string         `json:"model_name"`
			Info map[string]any `json:"model_info"`
		} `json:"data"`
	}
	if status != http.StatusOK || json.Unmarshal(b, &list) != nil {
		return nil
	}
	out := map[string]bool{}
	for _, m := range list.Data {
		if v, _ := m.Info["keepalive"].(bool); v && m.Name != "" {
			out[m.Name] = true
		}
	}
	return out
}

func (k *keepAliver) send(ctx context.Context, a *keepAccount, model string) {
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"keepalive":  true,
		"max_tokens": 1,
		"messages":   []map[string]string{{"role": "user", "content": "keepalive"}},
	})
	b, status := k.do(ctx, a, http.MethodPost, "/chat/completions", body)
	if status != http.StatusOK {
		k.Log.Debug("keep-alive not taken", "account", a.name, "model", model, "status", status)
		return
	}
	var res struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	_ = json.Unmarshal(b, &res)
	text := ""
	if len(res.Choices) > 0 {
		text = res.Choices[0].Message.Content
	}
	if !strings.HasPrefix(text, "keepalive:") {
		// The model itself answered: this server does not know keep-alives
		// after all.
		a.off = true
		k.Log.Warn("the server answered a keep-alive like a request; sending no more", "account", a.name, "model", model)
		return
	}
	k.Log.Debug("keep-alive", "account", a.name, "model", model, "answer", text)
}
