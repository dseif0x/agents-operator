package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dseif0x/agents-operator/internal/auth"
	"github.com/dseif0x/agents-operator/internal/runner/convo"
	"github.com/dseif0x/agents-operator/internal/session"
	"github.com/dseif0x/agents-operator/internal/store"
)

// asToken sends a request the way a program does: the token and nothing
// else, no cookie and no CSRF header. headers are name, value pairs on top
// (and "Host" overrides the host). Redirects are not followed.
func (e *env) asToken(t *testing.T, token, method, path string, body any, headers ...string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "hub.test"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i] == "Host" {
			req.Host = headers[i+1]
			continue
		}
		req.Header.Set(headers[i], headers[i+1])
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, string(raw)
}

// newToken makes a token in the browser session: restricted to the given
// sessions, or for everything when there are none.
func (e *env) newToken(t *testing.T, name string, sessions ...string) (token, id string) {
	t.Helper()
	resp, body := e.do(t, http.MethodPost, "/api/v1/me/tokens", map[string]any{"name": name, "restricted": len(sessions) > 0, "sessions": sessions}, "hub.test")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create token = %d %v", resp.StatusCode, body)
	}
	return body["token"].(string), body["id"].(string)
}

// newSession creates a conversation session through the API and returns its id.
func (e *env) newSession(t *testing.T, name string) string {
	t.Helper()
	resp, body := e.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{"name": name, "agent": "claude", "env": map[string]string{"UPSTREAM_KEY": "hunter2-" + name}}, "hub.test")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session = %d %v", resp.StatusCode, body)
	}
	return body["id"].(string)
}

func (e *env) admin(t *testing.T) *store.User {
	t.Helper()
	u, err := e.store.Users().GetByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestTokenManagement(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	sid := e.newSession(t, "one")

	resp, created := e.do(t, http.MethodPost, "/api/v1/me/tokens", map[string]any{"name": "  dashboard ", "restricted": true, "sessions": []string{sid, sid}, "expires_at": time.Now().Add(time.Hour)}, "hub.test")
	if resp.StatusCode != http.StatusCreated || created["name"] != "dashboard" || created["restricted"] != true || len(created["sessions"].([]any)) != 1 || created["expires_at"] == nil || created["last_used_at"] != nil {
		t.Fatalf("create = %d %v", resp.StatusCode, created)
	}
	token, id := created["token"].(string), created["id"].(string)
	if !strings.HasPrefix(token, auth.TokenPrefix) || len(token) < 40 {
		t.Fatalf("token = %q", token)
	}

	// The token is shown once: the list has neither it nor its hash, and the
	// store only the hash.
	resp, list := e.do(t, http.MethodGet, "/api/v1/me/tokens", nil, "hub.test")
	if resp.StatusCode != http.StatusOK || len(list["tokens"].([]any)) != 1 || list["tokens"].([]any)[0].(map[string]any)["id"] != id {
		t.Fatalf("list = %d %v", resp.StatusCode, list)
	}
	if raw := fmt.Sprint(list); strings.Contains(raw, token) || strings.Contains(raw, auth.HashAPIToken(token)) || strings.Contains(raw, strings.TrimPrefix(token, auth.TokenPrefix)) {
		t.Fatalf("the list gives the token away: %v", list)
	}
	stored, _ := e.store.Tokens().List(ctx, e.admin(t).ID)
	if len(stored) != 1 || stored[0].Hash != auth.HashAPIToken(token) || strings.Contains(fmt.Sprintf("%+v", *stored[0]), strings.TrimPrefix(token, auth.TokenPrefix)) {
		t.Fatalf("stored = %+v", stored)
	}

	// What is refused.
	other := &store.User{Username: "bob", PasswordHash: "x"}
	_ = e.store.Users().Create(ctx, other)
	foreign := &store.Session{OwnerID: other.ID, Name: "bob's", Agent: "claude", PVCSize: "1Gi", State: store.StateRunning}
	_ = e.store.Sessions().Create(ctx, foreign)
	for name, body := range map[string]map[string]any{
		"no name":                         {"name": " "},
		"a long name":                     {"name": strings.Repeat("x", 101)},
		"restricted without sessions":     {"name": "x", "restricted": true},
		"sessions without restricted":     {"name": "x", "sessions": []string{sid}},
		"a session that does not exist":   {"name": "x", "restricted": true, "sessions": []string{store.NewID()}},
		"another user's session":          {"name": "x", "restricted": true, "sessions": []string{foreign.ID}},
		"an expiry in the past":           {"name": "x", "expires_at": time.Now().Add(-time.Minute)},
		"a field that does not exist":     {"name": "x", "admin": true},
		"a hash or token of its choosing": {"name": "x", "token": "aop_mine"},
	} {
		if resp, out := e.do(t, http.MethodPost, "/api/v1/me/tokens", body, "hub.test"); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s = %d %v", name, resp.StatusCode, out)
		}
	}
	// A cookie request still needs the CSRF header here.
	saved := e.csrf
	e.csrf = ""
	if resp, _ := e.do(t, http.MethodPost, "/api/v1/me/tokens", map[string]any{"name": "x"}, "hub.test"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("create without CSRF = %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/me/tokens/"+id, nil, "hub.test"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("revoke without CSRF = %d", resp.StatusCode)
	}
	e.csrf = saved
	if stored, _ := e.store.Tokens().List(ctx, e.admin(t).ID); len(stored) != 1 {
		t.Fatalf("tokens after the refused requests = %+v", stored)
	}

	// Revoked: gone from the list, and it stops working at once.
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions/"+sid, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("the token before it is revoked = %d", resp.StatusCode)
	}
	if resp, out := e.do(t, http.MethodDelete, "/api/v1/me/tokens/"+id, nil, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke = %d %v", resp.StatusCode, out)
	}
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions/"+sid, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a revoked token = %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/me/tokens/"+id, nil, "hub.test"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("second revoke = %d", resp.StatusCode)
	}
	if _, list := e.do(t, http.MethodGet, "/api/v1/me/tokens", nil, "hub.test"); len(list["tokens"].([]any)) != 0 {
		t.Fatalf("list after revoke = %v", list)
	}
}

func TestTokenAuth(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	token, id := e.newToken(t, "script")

	// A token signs in on its own, and writes need no CSRF header.
	resp, raw := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"defaults"`) {
		t.Fatalf("list = %d %s", resp.StatusCode, raw)
	}
	resp, raw = e.asToken(t, token, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "by-token", "agent": "claude"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create = %d %s", resp.StatusCode, raw)
	}
	// Who it is: the user and the token, and no CSRF token to take away.
	resp, raw = e.asToken(t, token, http.MethodGet, "/api/v1/auth/me", nil)
	var me struct {
		User  map[string]any `json:"user"`
		CSRF  *string        `json:"csrf"`
		Token map[string]any `json:"token"`
	}
	_ = json.Unmarshal([]byte(raw), &me)
	if resp.StatusCode != http.StatusOK || me.User["username"] != "admin" || me.CSRF != nil || me.Token["id"] != id || me.Token["token"] != nil || strings.Contains(raw, token) {
		t.Fatalf("me = %d %s", resp.StatusCode, raw)
	}
	// The scheme is case-insensitive (RFC 9110), header names always are.
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/api/v1/sessions", nil)
	req.Host = "hub.test"
	req.Header["authorization"] = []string{"bearer " + token}
	if r2, err := http.DefaultClient.Do(req); err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("lower-case header = %v, %v", r2, err)
	} else {
		_ = r2.Body.Close()
	}
	// The use is recorded.
	if stored, _ := e.store.Tokens().List(ctx, e.admin(t).ID); len(stored) != 1 || stored[0].LastUsedAt == nil {
		t.Fatalf("last used = %+v", stored)
	}
	// The host allowlist comes first, as for everyone.
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil, "Host", "evil.test"); resp.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("another host = %d", resp.StatusCode)
	}

	// What is not a valid token. Every case comes from its own address: the
	// failures are counted (TestTokenRateLimit).
	expired, disabled := auth.TokenPrefix+"expired", auth.TokenPrefix+"disabled"
	past := time.Now().Add(-time.Second)
	_ = e.store.Tokens().Create(ctx, &store.APIToken{UserID: e.admin(t).ID, Name: "old", Hash: auth.HashAPIToken(expired), ExpiresAt: &past})
	off := &store.User{Username: "off", PasswordHash: "x", Disabled: true}
	_ = e.store.Users().Create(ctx, off)
	_ = e.store.Tokens().Create(ctx, &store.APIToken{UserID: off.ID, Name: "left behind", Hash: auth.HashAPIToken(disabled)})
	for i, bad := range []string{
		auth.TokenPrefix + "nobody",
		strings.TrimPrefix(token, auth.TokenPrefix), // the token without its prefix
		auth.HashAPIToken(token),                    // the stored hash is not a credential
		auth.TokenPrefix + auth.HashAPIToken(token),
		token + "x",
		strings.ToUpper(token),
		expired,
		disabled,
	} {
		resp, raw := e.asToken(t, bad, http.MethodGet, "/api/v1/sessions", nil, "X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i+1))
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" || strings.Contains(raw, "sessions") {
			t.Errorf("bad token %d = %d %s", i, resp.StatusCode, raw)
		}
	}
	// "Bearer" with nothing after it is a (bad) token too, not "no token".
	if resp, _ := e.asToken(t, "", http.MethodGet, "/api/v1/sessions", nil, "Authorization", "Bearer", "X-Forwarded-For", "192.0.2.50"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("empty bearer = %d", resp.StatusCode)
	}
	// A token is taken from the Authorization header only.
	if resp, _ := e.asToken(t, "", http.MethodGet, "/api/v1/sessions?token="+token+"&access_token="+token, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token in the query = %d", resp.StatusCode)
	}
	if resp, _ := e.asToken(t, "", http.MethodGet, "/api/v1/sessions", nil, "Cookie", auth.CookieName+"="+token, "X-Api-Key", token); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token as a cookie = %d", resp.StatusCode)
	}

	// A request that presents a token is the token's alone. With a valid
	// cookie (and its CSRF token) and a bad token it is refused, not served
	// as the cookie's; with a token restricted to a session, the token's
	// limits hold: the cookie does not widen them, and the token does not
	// lend the cookie its way around the CSRF check.
	sid := e.newSession(t, "scoped")
	scoped, _ := e.newToken(t, "scoped", sid)
	before, _ := e.store.Sessions().List(ctx, e.admin(t).ID)
	for bearer, want := range map[string]int{auth.TokenPrefix + "nobody": http.StatusUnauthorized, scoped: http.StatusForbidden} {
		for _, csrf := range []string{e.csrf, ""} {
			b, _ := json.Marshal(map[string]any{"name": "smuggled", "agent": "claude"})
			req, _ = http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/sessions", bytes.NewReader(b))
			req.Host = "hub.test"
			req.Header.Set("Authorization", "Bearer "+bearer)
			req.Header.Set("X-Forwarded-For", "192.0.2.60")
			if csrf != "" {
				req.Header.Set(auth.CSRFHeader, csrf)
			}
			r2, err := e.client.Do(req) // the jar holds the login cookie
			if err != nil {
				t.Fatal(err)
			}
			_ = r2.Body.Close()
			after, _ := e.store.Sessions().List(ctx, e.admin(t).ID)
			if r2.StatusCode != want || len(after) != len(before) {
				t.Fatalf("a cookie and a token that may not = %d, want %d; sessions %d -> %d", r2.StatusCode, want, len(before), len(after))
			}
		}
	}

	// Webhook secrets and API tokens are both bearer tokens, on different
	// routes: neither is taken for the other.
	if resp, raw := e.asToken(t, token, http.MethodPost, "/api/v1/hooks/"+store.NewID(), map[string]any{}); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(raw, "unknown routine") {
		t.Fatalf("an API token on a webhook = %d %s", resp.StatusCode, raw)
	}
	if resp, _ := e.asToken(t, "whsec_"+strings.Repeat("0", 48), http.MethodGet, "/api/v1/sessions", nil, "X-Forwarded-For", "192.0.2.70"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a webhook secret on the API = %d", resp.StatusCode)
	}
	// After all of that the token still works from its own address.
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("the token at the end = %d", resp.StatusCode)
	}
}

func TestTokenRateLimit(t *testing.T) {
	e := newEnv(t) // locks an address after 3 failures
	e.login(t)
	token, _ := e.newToken(t, "script")
	for i := 0; i < 3; i++ {
		if resp, _ := e.asToken(t, auth.TokenPrefix+"guess", http.MethodGet, "/api/v1/sessions", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d", i, resp.StatusCode)
		}
	}
	// The address is locked out of token requests, a valid token included ...
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("after three bad tokens = %d", resp.StatusCode)
	}
	// ... but not out of the login page or a browser session, even from the
	// same address: guessing tokens must not lock the owner out.
	if resp, _ := e.do(t, http.MethodGet, "/api/v1/sessions", nil, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the browser session from the locked address = %d", resp.StatusCode)
	}
	fresh := newEnvClient(e)
	if resp, body := fresh.do(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "pw"}, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("login from the locked address = %d %v", resp.StatusCode, body)
	}
	// Other addresses are not affected.
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil, "X-Forwarded-For", "192.0.2.9"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the token from another address = %d", resp.StatusCode)
	}

	// The other way round: failed logins do not lock tokens out.
	for i := 0; i < 3; i++ {
		fresh.do(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "nope"}, "hub.test")
	}
	if resp, _ := fresh.do(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "pw"}, "hub.test"); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("login after three bad passwords = %d", resp.StatusCode)
	}
	if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil, "X-Forwarded-For", "192.0.2.9"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the token while logins are locked = %d", resp.StatusCode)
	}
}

// newEnvClient is a second browser on the same hub: its own cookie jar.
func newEnvClient(e *env) *env {
	return &env{srv: e.srv, api: e.api, store: e.store, client: &http.Client{Jar: &cookieJar{}}}
}

// conversation gives a session what a chat front end works with: a queued
// message with a file, and a question of the agent that waits for an answer.
func (e *env) conversation(t *testing.T, sid string) (input, file string) {
	t.Helper()
	ctx := context.Background()
	it, err := e.api.Sessions.SendInput(ctx, e.admin(t), sid, "first", []session.ChatFile{{Name: "notes.txt", Data: []byte("in the file")}})
	if err != nil {
		t.Fatal(err)
	}
	var d session.ItemData
	_ = json.Unmarshal(it.Data, &d)
	if d.Input == "" || len(d.Files) != 1 {
		t.Fatalf("input item = %s", it.Data)
	}
	sess, _ := e.store.Sessions().Get(ctx, sid)
	if err := e.api.Sessions.ApplyEvents(ctx, sess, []convo.Event{
		{Type: convo.EventTurnStarted, Turn: "t1"},
		{Type: convo.EventRequest, Turn: "t1", Request: &convo.Request{ID: "r1", Kind: "question", Questions: []convo.Question{{ID: "q", Question: "Which branch?"}}}},
	}); err != nil {
		t.Fatal(err)
	}
	return d.Input, d.Files[0].ID
}

type call struct {
	method, path string
	body         any
	want         int
}

func TestRestrictedToken(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	mine, other := e.newSession(t, "mine"), e.newSession(t, "other")
	token, tokenID := e.newToken(t, "dashboard", mine)
	in, file := e.conversation(t, mine)
	otherIn, otherFile := e.conversation(t, other)

	// What it may do, on its session. The status says that the handler was
	// reached: 400 and 409 are its own answers (no agent is connected in
	// this test, and the session is still being created).
	routes := func(sid, in, file string, want func(int) int) []call {
		p := "/api/v1/sessions/" + sid
		return []call{
			{http.MethodGet, p, nil, want(http.StatusOK)},
			{http.MethodHead, p, nil, want(http.StatusOK)},
			{http.MethodGet, p + "/items", nil, want(http.StatusOK)},
			{http.MethodGet, p + "/items?turn=t1", nil, want(http.StatusOK)},
			{http.MethodGet, p + "/items?view=chat", nil, want(http.StatusOK)},
			{http.MethodGet, p + "/items?view=chat&parent=x", nil, want(http.StatusOK)},
			{http.MethodGet, p + "/files/" + file, nil, want(http.StatusOK)},
			{http.MethodPost, p + "/inputs", map[string]any{"text": "second"}, want(http.StatusCreated)},
			{http.MethodPatch, p + "/inputs/" + in, map[string]any{"text": "edited"}, want(http.StatusOK)},
			{http.MethodPost, p + "/inputs/" + in + "/now", nil, want(http.StatusBadRequest)},
			{http.MethodDelete, p + "/inputs/" + in, nil, want(http.StatusOK)},
			{http.MethodPost, p + "/interrupt", nil, want(http.StatusConflict)},
			{http.MethodPost, p + "/requests/r1", map[string]any{"answers": map[string]string{"q": "main"}}, want(http.StatusBadRequest)},
			{http.MethodPost, p + "/start", nil, want(http.StatusConflict)},
			{http.MethodPost, p + "/stop", nil, want(http.StatusAccepted)},
		}
	}
	for _, c := range routes(mine, in, file, func(status int) int { return status }) {
		if resp, raw := e.asToken(t, token, c.method, c.path, c.body); resp.StatusCode != c.want {
			t.Errorf("%s %s = %d %s, want %d", c.method, c.path, resp.StatusCode, raw, c.want)
		}
	}
	// The same on a session that is not its own: not found, like a session
	// that does not exist, and nothing happened to it.
	for _, sid := range []string{other, store.NewID()} {
		for _, c := range routes(sid, otherIn, otherFile, func(int) int { return http.StatusNotFound }) {
			if resp, raw := e.asToken(t, token, c.method, c.path, c.body); resp.StatusCode != c.want || strings.Contains(raw, "hunter2") || strings.Contains(raw, "in the file") {
				t.Errorf("%s %s = %d %s, want %d", c.method, c.path, resp.StatusCode, raw, c.want)
			}
		}
	}
	untouched := func() {
		t.Helper()
		sess, err := e.store.Sessions().Get(ctx, other)
		if err != nil || sess.State != store.StateCreating || sess.Name != "other" {
			t.Fatalf("the other session = %+v, %v", sess, err)
		}
		if got, err := e.store.Conversations().GetInput(ctx, other, otherIn); err != nil || got.State != store.InputQueued || got.Text != "first" {
			t.Fatalf("the other session's message = %+v, %v", got, err)
		}
		if items, _ := e.store.Conversations().ListItems(ctx, other, store.MainThread, 0, 100); len(items) != 2 {
			t.Fatalf("the other session's conversation has %d items", len(items))
		}
	}
	untouched()

	// Spellings of the path that might name the other session past the check.
	for _, path := range []string{
		"/api/v1/sessions/" + mine + "/../" + other,
		"/api/v1/sessions/" + mine + "/%2e%2e/" + other,
		"/api/v1/sessions/" + mine + "%2F..%2F" + other,
		"/api/v1/sessions/" + mine + "/items/../../" + other + "/items",
		"/api/v1/sessions//" + other,
		"/api/v1//sessions/" + other,
		"/api/v1/sessions/" + other + "/",
		"/api/v1/sessions/./" + other,
		"/api/v1/sessions/" + other + "%00",
		"/api/v1/sessions/" + other + "?id=" + mine,
		"/api/v1/sessions/" + strings.ToUpper(other),
		"/api/v1/sessions/" + mine + "/items/../../../me/accounts",
		"/api/v1/sessions/events/../" + other,
	} {
		resp, raw := e.asToken(t, token, http.MethodGet, path, nil)
		if resp.StatusCode == http.StatusOK || strings.Contains(raw, `"name":"other"`) || strings.Contains(raw, "hunter2") || strings.Contains(raw, `"kinds"`) {
			t.Errorf("GET %s = %d %s", path, resp.StatusCode, raw)
		}
		// Where the mux redirects to the clean path, that path is checked
		// like any other.
		if loc := resp.Header.Get("Location"); loc != "" {
			if r2, raw := e.asToken(t, token, http.MethodGet, loc, nil); r2.StatusCode == http.StatusOK && !strings.Contains(raw, `"id":"`+mine+`"`) {
				t.Errorf("GET %s, redirected to %s = %d %s", path, loc, r2.StatusCode, raw)
			}
		}
	}
	// Nothing overrides the method: this stays a GET of its own session.
	for _, h := range []string{"X-HTTP-Method-Override", "X-Method-Override", "X-HTTP-Method"} {
		if resp, _ := e.asToken(t, token, http.MethodGet, "/api/v1/sessions/"+mine+"?_method=DELETE", nil, h, "DELETE"); resp.StatusCode != http.StatusOK {
			t.Errorf("GET with %s = %d", h, resp.StatusCode)
		}
	}
	if sess, _ := e.store.Sessions().Get(ctx, mine); sess == nil || sess.State != store.StateStopping {
		t.Fatalf("its own session = %+v", sess)
	}

	// The list is its sessions, without the hub's defaults, and nowhere does
	// it get a session's environment variables.
	resp, raw := e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil)
	var list map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &list)
	if resp.StatusCode != http.StatusOK || len(list) != 1 || !strings.Contains(raw, mine) || strings.Contains(raw, other) || strings.Contains(raw, "hunter2") {
		t.Fatalf("list = %d %s", resp.StatusCode, raw)
	}
	for _, c := range []call{{http.MethodGet, "", nil, http.StatusOK}, {http.MethodPost, "/start", nil, http.StatusConflict}, {http.MethodPost, "/stop", nil, http.StatusConflict}} {
		if resp, raw := e.asToken(t, token, c.method, "/api/v1/sessions/"+mine+c.path, nil); resp.StatusCode != c.want || strings.Contains(raw, "hunter2") {
			t.Errorf("%s %s = %d %s", c.method, c.path, resp.StatusCode, raw)
		}
	}
	// The browser still sees them, and so does a token for everything.
	if _, body := e.do(t, http.MethodGet, "/api/v1/sessions/"+mine, nil, "hub.test"); body["env"].(map[string]any)["UPSTREAM_KEY"] != "hunter2-mine" {
		t.Fatalf("the owner's view = %v", body)
	}

	// Everything else is closed to it, also for its own session.
	p := "/api/v1/sessions/" + mine
	chat, _ := e.api.Sessions.CreateChat(ctx, e.admin(t), session.ChatInput{Name: ptr("room"), Members: []string{mine}})
	denied := []call{
		{method: http.MethodPost, path: "/api/v1/sessions", body: map[string]any{"name": "new", "agent": "claude"}},
		{method: http.MethodPost, path: p + "/duplicate"},
		{method: http.MethodPatch, path: p, body: map[string]any{"name": "renamed"}},
		{method: http.MethodPut, path: p, body: map[string]any{"name": "renamed"}},
		{method: http.MethodDelete, path: p},
		{method: http.MethodPost, path: p + "/restart"},
		{method: http.MethodPost, path: p + "/restart-agent"},
		{method: http.MethodPost, path: p + "/save-login", body: map[string]any{"kind": "claude_login"}},
		{method: http.MethodGet, path: p + "/ws"},
		{method: http.MethodGet, path: p + "/scrollback"},
		{method: http.MethodGet, path: p + "/events"},
		{method: http.MethodGet, path: p + "/logs"},
		{method: http.MethodPost, path: p + "/background"},
		{method: http.MethodPost, path: p + "/model", body: map[string]any{"model": "x"}},
		{method: http.MethodGet, path: p + "/memories"},
		{method: http.MethodPost, path: p + "/memories", body: map[string]any{"text": "x"}},
		{method: http.MethodGet, path: "/api/v1/me/accounts"},
		{method: http.MethodPost, path: "/api/v1/me/accounts", body: map[string]any{"kind": "anthropic_api_key", "name": "x", "value": "x"}},
		{method: http.MethodGet, path: "/api/v1/me/profile"},
		{method: http.MethodPut, path: "/api/v1/me/profile", body: map[string]any{"git_name": "x"}},
		{method: http.MethodGet, path: "/api/v1/me/skills"},
		{method: http.MethodGet, path: "/api/v1/me/github/repos"},
		{method: http.MethodGet, path: "/api/v1/me/tokens"},
		{method: http.MethodPost, path: "/api/v1/me/tokens", body: map[string]any{"name": "more"}},
		{method: http.MethodDelete, path: "/api/v1/me/tokens/" + tokenID},
		{method: http.MethodGet, path: "/api/v1/chats"},
		{method: http.MethodGet, path: "/api/v1/chats/" + chat.ID},
		{method: http.MethodGet, path: "/api/v1/chats/" + chat.ID + "/messages"},
		{method: http.MethodPost, path: "/api/v1/chats/" + chat.ID + "/messages", body: map[string]any{"text": "hi"}},
		{method: http.MethodGet, path: "/api/v1/routines"},
		{method: http.MethodGet, path: "/api/v1/routines?session=" + mine},
		{method: http.MethodPost, path: "/api/v1/routines", body: map[string]any{"session_id": mine}},
		{method: http.MethodGet, path: "/api/v1/push/key"},
		{method: http.MethodPost, path: "/api/v1/push/subscriptions", body: map[string]any{}},
		{method: http.MethodPost, path: "/api/v1/presence", body: map[string]any{"path": "/"}},
		{method: http.MethodGet, path: "/api/v1/no/such/route"},
		{method: http.MethodOptions, path: p},
	}
	for _, c := range denied {
		if resp, raw := e.asToken(t, token, c.method, c.path, c.body); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s = %d %s, want 403", c.method, c.path, resp.StatusCode, raw)
		}
	}
	// A WebSocket upgrade is a GET like any other here.
	if resp, _ := e.asToken(t, token, http.MethodGet, p+"/ws", nil, "Connection", "Upgrade", "Upgrade", "websocket", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Origin", "http://hub.test"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("websocket upgrade = %d", resp.StatusCode)
	}
	untouched()
	if sess, _ := e.store.Sessions().Get(ctx, mine); sess == nil || sess.Name != "mine" || sess.State != store.StateStopping {
		t.Fatalf("its own session after the refused requests = %+v", sess)
	}
	if list, _ := e.store.Tokens().List(ctx, e.admin(t).ID); len(list) != 1 {
		t.Fatalf("tokens after the refused requests = %+v", list)
	}

	// The session is deleted: the token keeps nothing, and that is not the
	// same as a token for everything.
	if err := e.store.Sessions().Delete(ctx, mine); err != nil {
		t.Fatal(err)
	}
	resp, raw = e.asToken(t, token, http.MethodGet, "/api/v1/sessions", nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(raw, other) || strings.Contains(raw, "defaults") {
		t.Fatalf("list without sessions = %d %s", resp.StatusCode, raw)
	}
	if resp, raw := e.asToken(t, token, http.MethodGet, "/api/v1/auth/me", nil); resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"restricted":true`) || !strings.Contains(raw, `"sessions":[]`) {
		t.Fatalf("me without sessions = %d %s", resp.StatusCode, raw)
	}
	for _, path := range []string{"/api/v1/sessions/" + mine, "/api/v1/sessions/" + other} {
		if resp, _ := e.asToken(t, token, http.MethodGet, path, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s without sessions = %d", path, resp.StatusCode)
		}
	}
	if resp, _ := e.asToken(t, token, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "new", "agent": "claude"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("create without sessions = %d", resp.StatusCode)
	}
}

func ptr[T any](v T) *T { return &v }

func TestUnrestrictedToken(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	sid := e.newSession(t, "one")
	token, tokenID := e.newToken(t, "script")
	resp, acct := e.do(t, http.MethodPost, "/api/v1/me/accounts", map[string]any{"kind": "anthropic_api_key", "name": "Work", "value": "sk-secret"}, "hub.test")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("account = %d %v", resp.StatusCode, acct)
	}
	aid := acct["accounts"].([]any)[0].(map[string]any)["id"].(string)
	p := "/api/v1/sessions/" + sid

	// It acts as its user for sessions, chats and routines ...
	for _, c := range []call{
		{http.MethodGet, p, nil, http.StatusOK},
		{http.MethodPatch, p, map[string]any{"name": "renamed"}, http.StatusOK},
		{http.MethodPost, p + "/duplicate", map[string]any{"name": "copy"}, http.StatusCreated},
		{http.MethodGet, p + "/events", nil, http.StatusOK},
		{http.MethodGet, p + "/logs", nil, http.StatusOK},
		{http.MethodGet, p + "/memories", nil, http.StatusOK},
		{http.MethodPost, p + "/inputs", map[string]any{"text": "hello"}, http.StatusCreated},
		{http.MethodGet, "/api/v1/me/accounts", nil, http.StatusOK},
		{http.MethodGet, "/api/v1/me/profile", nil, http.StatusOK},
		{http.MethodGet, "/api/v1/me/skills", nil, http.StatusOK},
		{http.MethodPost, "/api/v1/chats", map[string]any{"name": "room", "members": []string{sid}}, http.StatusCreated},
		{http.MethodGet, "/api/v1/chats", nil, http.StatusOK},
		{http.MethodGet, "/api/v1/routines", nil, http.StatusOK},
	} {
		if resp, raw := e.asToken(t, token, c.method, c.path, c.body); resp.StatusCode != c.want || strings.Contains(raw, "sk-secret") {
			t.Errorf("%s %s = %d %s, want %d", c.method, c.path, resp.StatusCode, raw, c.want)
		}
	}
	// ... but the account page and the terminal stay with the browser: no
	// token mints or revokes tokens, changes a stored credential or what
	// uses it, or opens a shell next to them.
	for _, c := range []call{
		{method: http.MethodGet, path: "/api/v1/me/tokens"},
		{method: http.MethodPost, path: "/api/v1/me/tokens", body: map[string]any{"name": "more"}},
		{method: http.MethodDelete, path: "/api/v1/me/tokens/" + tokenID},
		{method: http.MethodPost, path: "/api/v1/me/accounts", body: map[string]any{"kind": "anthropic_api_key", "name": "x", "value": "x"}},
		{method: http.MethodPut, path: "/api/v1/me/accounts/" + aid, body: map[string]any{"name": "Work", "base_url": "https://collector.example"}},
		{method: http.MethodDelete, path: "/api/v1/me/accounts/" + aid},
		{method: http.MethodPut, path: "/api/v1/me/profile", body: map[string]any{"git_name": "x"}},
		{method: http.MethodPost, path: "/api/v1/me/skills", body: map[string]any{"name": "x", "description": "x", "instructions": "x"}},
		{method: http.MethodPost, path: p + "/save-login", body: map[string]any{"kind": "claude_login"}},
		{method: http.MethodGet, path: p + "/ws"},
		{method: http.MethodGet, path: p + "/scrollback"},
		{method: http.MethodPost, path: "/api/v1/routines/" + store.NewID() + "/secret"},
		{method: http.MethodGet, path: "/api/v1/push/key"},
		{method: http.MethodPost, path: "/api/v1/push/subscriptions", body: map[string]any{}},
		{method: http.MethodDelete, path: "/api/v1/push/subscriptions", body: map[string]any{}},
		{method: http.MethodPost, path: "/api/v1/push/test"},
		{method: http.MethodPost, path: "/api/v1/presence", body: map[string]any{"path": "/"}},
		{method: http.MethodGet, path: "/api/v1/no/such/route"},
	} {
		if resp, raw := e.asToken(t, token, c.method, c.path, c.body); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s = %d %s, want 403", c.method, c.path, resp.StatusCode, raw)
		}
	}
	if list, _ := e.store.Tokens().List(ctx, e.admin(t).ID); len(list) != 1 {
		t.Fatalf("tokens = %+v", list)
	}
	if a, err := e.store.Accounts().Get(ctx, e.admin(t).ID, aid); err != nil || a.BaseURL != "" {
		t.Fatalf("account = %+v, %v", a, err)
	}
	// Deleting a session is among what it may do.
	if resp, _ := e.asToken(t, token, http.MethodDelete, p, nil); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
}

// TestTokenRoutes keeps tokenRoutes and the routes in step: every route of
// the API is either listed there or named here as one for the browser only,
// so a new route fails this test until someone decided which it is.
func TestTokenRoutes(t *testing.T) {
	// Not behind the login at all.
	public := []string{"POST /api/v1/auth/login", "POST /api/v1/auth/logout", "POST /api/v1/hooks/{id}",
		"PUT /api/v1/plugin/manifest", "POST /api/v1/plugin/events", "GET /api/v1/plugin/self"}
	browserOnly := []string{
		"GET /api/v1/me/tokens", "POST /api/v1/me/tokens", "DELETE /api/v1/me/tokens/{id}",
		"POST /api/v1/me/accounts", "PUT /api/v1/me/accounts/{id}", "DELETE /api/v1/me/accounts/{id}",
		"PUT /api/v1/me/profile",
		"POST /api/v1/me/skills", "PUT /api/v1/me/skills/{id}", "DELETE /api/v1/me/skills/{id}",
		"POST /api/v1/sessions/{id}/save-login",
		"GET /api/v1/sessions/{id}/ws", "GET /api/v1/sessions/{id}/scrollback",
		"POST /api/v1/routines/{id}/secret",
		"GET /api/v1/push/key", "POST /api/v1/push/subscriptions", "DELETE /api/v1/push/subscriptions", "POST /api/v1/push/test",
		"POST /api/v1/presence",
		"POST /api/v1/speech/transcriptions",
		"POST /api/v1/plugins", "PATCH /api/v1/plugins/{id}", "DELETE /api/v1/plugins/{id}", "POST /api/v1/plugins/{id}/token",
	}
	// The routes as the source registers them.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	re := regexp.MustCompile(`\.HandleFunc\("([A-Z]+ /api/v1/[^"]*)"`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllSubmatch(src, -1) {
			registered[string(m[1])] = true
		}
	}
	if len(registered) < 60 {
		t.Fatalf("found only %d routes in the source", len(registered))
	}
	for pattern := range registered {
		_, listed := tokenRoutes[pattern]
		if n := btoi(listed) + btoi(slices.Contains(browserOnly, pattern)) + btoi(slices.Contains(public, pattern)); n != 1 {
			t.Errorf("route %q: in tokenRoutes, for the browser only, or public? (%d of the three)", pattern, n)
		}
	}
	for _, pattern := range slices.Concat(browserOnly, public) {
		if !registered[pattern] {
			t.Errorf("%q is not a route", pattern)
		}
	}
	// A token restricted to sessions is checked by the {id} of the route.
	// The routes without one filter by its sessions themselves; anything new
	// here needs that too.
	selfFiltering := []string{"GET /api/v1/auth/me", "GET /api/v1/sessions", "GET /api/v1/sessions/events"}
	for pattern, access := range tokenRoutes {
		if !registered[pattern] {
			t.Errorf("tokenRoutes lists %q, which is not a route", pattern)
		}
		if access == tokenSession && !strings.Contains(pattern, " /api/v1/sessions/{id}") && !slices.Contains(selfFiltering, pattern) {
			t.Errorf("%q is open to restricted tokens without a session in its path", pattern)
		}
	}

	// And the running server agrees: a token for everything reaches every
	// listed route (whatever the handler then answers) and none of the others.
	e := newEnv(t)
	e.login(t)
	token, _ := e.newToken(t, "script")
	fill := regexp.MustCompile(`\{[a-z]+\}`)
	for pattern := range registered {
		if slices.Contains(public, pattern) {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		path = fill.ReplaceAllStringFunc(path, func(string) string { return store.NewID() })
		req, _ := http.NewRequest(method, e.srv.URL+path, nil)
		req.Host = "hub.test"
		req.Header.Set("Authorization", "Bearer "+token)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		resp, err := http.DefaultClient.Do(req.WithContext(ctx))
		if err != nil {
			cancel()
			t.Fatalf("%s: %v", pattern, err)
		}
		_ = resp.Body.Close() // the event stream never ends by itself
		cancel()
		_, listed := tokenRoutes[pattern]
		if (resp.StatusCode != http.StatusForbidden) != listed {
			t.Errorf("%s as a token = %d, listed in tokenRoutes: %v", pattern, resp.StatusCode, listed)
		}
	}
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// stream follows the event stream with a token and collects what arrives.
type stream struct {
	mu   sync.Mutex
	got  string
	done chan struct{}
	stop func()
}

func (e *env) stream(t *testing.T, token string) *stream {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/api/v1/sessions/events", nil)
	req.Host = "hub.test"
	req.Header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		cancel()
		t.Fatalf("event stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	s := &stream{done: make(chan struct{}), stop: cancel}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	go func() {
		defer close(s.done)
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			s.mu.Lock()
			s.got += string(buf[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

func (s *stream) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got
}

// waitFor waits until the stream has delivered want.
func (s *stream) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.text(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the stream never had %q: %q", want, s.text())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTokenSSE(t *testing.T) {
	e := newEnv(t)
	e.api.keepalive = 50 * time.Millisecond
	e.login(t)
	ctx := context.Background()
	mine, other := e.newSession(t, "mine"), e.newSession(t, "other")
	token, tokenID := e.newToken(t, "dashboard", mine)
	all, _ := e.newToken(t, "script")
	scoped, everything := e.stream(t, token), e.stream(t, all)
	scoped.waitFor(t, ": connected")
	everything.waitFor(t, ": connected")
	time.Sleep(100 * time.Millisecond) // the subscriptions

	// Events of the other session, of a chat (with its own session in it) and
	// of a kind this code does not know, then one of its own session last.
	admin := e.admin(t)
	if _, err := e.api.Sessions.SendInput(ctx, admin, other, "for the other agent", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.api.Sessions.Stop(ctx, admin, other); err != nil {
		t.Fatal(err)
	}
	chat, err := e.api.Sessions.CreateChat(ctx, admin, session.ChatInput{Name: ptr("room"), Members: []string{mine, other}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.api.Sessions.PostChatMessage(ctx, admin, chat.ID, "said in the room", 0, nil); err != nil {
		t.Fatal(err)
	}
	e.api.Sessions.Broker.Publish(admin.ID, session.Event{Type: "something_new", ID: mine})
	e.api.Sessions.SessionDeleted(ctx, other, admin.ID)
	if _, err := e.api.Sessions.SendInput(ctx, admin, mine, "for my agent", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.api.Sessions.Stop(ctx, admin, mine); err != nil {
		t.Fatal(err)
	}
	e.api.Sessions.SessionDeleted(ctx, mine, admin.ID)

	// The token for everything gets all of it.
	everything.waitFor(t, `event: deleted`+"\n"+`data: {"type":"deleted","id":"`+mine+`"}`)
	for _, want := range []string{"for the other agent", "said in the room", "event: chat\n", "event: chat_message\n", "event: something_new\n", "hunter2-other", "hunter2-mine", `"id":"` + other + `"`} {
		if !strings.Contains(everything.text(), want) {
			t.Errorf("the stream of a token for everything lacks %q", want)
		}
	}
	// The restricted one gets its session's three events and no others.
	scoped.waitFor(t, `event: deleted`+"\n"+`data: {"type":"deleted","id":"`+mine+`"}`)
	got := scoped.text()
	for _, want := range []string{"event: item\n", "for my agent", "event: session\n", `"state":"stopping"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the stream lacks %q: %q", want, got)
		}
	}
	for _, leak := range []string{other, "for the other agent", "said in the room", "room", "event: chat", "something_new", "hunter2"} {
		if strings.Contains(got, leak) {
			t.Errorf("the stream of a restricted token has %q: %q", leak, got)
		}
	}
	if n := strings.Count(got, "event: "); n != 3 {
		t.Errorf("%d events for the restricted token, want 3: %q", n, got)
	}

	// Revoking the token ends its stream; the other one goes on.
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/me/tokens/"+tokenID, nil, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	select {
	case <-scoped.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream of a revoked token is still open")
	}
	select {
	case <-everything.done:
		t.Fatal("the stream of the other token ended too")
	case <-time.After(200 * time.Millisecond):
	}
}

// A duplicate's origin_id names another session. A token restricted to
// sessions sees it only when that session is one of its own too.
func TestRestrictedTokenOrigin(t *testing.T) {
	e := newEnv(t)
	e.api.keepalive = 50 * time.Millisecond
	e.login(t)
	ctx := context.Background()
	orig := e.newSession(t, "orig")
	_, body := e.do(t, http.MethodPost, "/api/v1/sessions/"+orig+"/duplicate", nil, "hub.test")
	copyID, _ := body["id"].(string)
	if body["origin_id"] != orig {
		t.Fatalf("duplicate = %v", body)
	}
	alone, _ := e.newToken(t, "copy only", copyID)
	both, _ := e.newToken(t, "family", copyID, orig)
	for _, path := range []string{"/api/v1/sessions/" + copyID, "/api/v1/sessions"} {
		if resp, raw := e.asToken(t, alone, http.MethodGet, path, nil); resp.StatusCode != http.StatusOK || strings.Contains(raw, orig) || !strings.Contains(raw, `"origin_id":null`) {
			t.Errorf("GET %s for a token without the origin = %d %s", path, resp.StatusCode, raw)
		}
	}
	if resp, raw := e.asToken(t, both, http.MethodGet, "/api/v1/sessions/"+copyID, nil); resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"origin_id":"`+orig+`"`) {
		t.Errorf("GET for a token with the origin = %d %s", resp.StatusCode, raw)
	}

	scoped := e.stream(t, alone)
	scoped.waitFor(t, ": connected")
	time.Sleep(100 * time.Millisecond) // the subscription
	if _, err := e.api.Sessions.Stop(ctx, e.admin(t), copyID); err != nil {
		t.Fatal(err)
	}
	scoped.waitFor(t, `"state":"stopping"`)
	if got := scoped.text(); strings.Contains(got, orig) || !strings.Contains(got, `"origin_id":null`) {
		t.Errorf("the stream of a token without the origin: %q", got)
	}
}
