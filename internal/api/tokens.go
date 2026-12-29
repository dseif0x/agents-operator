package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dseif0x/agents-operator/internal/auth"
	"github.com/dseif0x/agents-operator/internal/session"
	"github.com/dseif0x/agents-operator/internal/store"
)

// ---- API tokens ----
//
// A program signs in with a personal API token (Authorization: Bearer)
// instead of the owner's password. A token is made, listed and revoked in
// the browser only; no token reaches these routes (tokenRoutes).

func (s *Server) apiTokenRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/me/tokens", s.listTokens)
	mux.HandleFunc("POST /api/v1/me/tokens", s.createToken)
	mux.HandleFunc("DELETE /api/v1/me/tokens/{id}", s.deleteToken)
}

// Limits of a user's tokens.
const (
	maxTokens        = 50
	maxTokenName     = 100
	maxTokenSessions = 100
)

// tokenJSON describes a token. The token itself is never part of it,
// except in the answer that creates it.
type tokenJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Restricted tokens reach only Sessions.
	Restricted bool       `json:"restricted"`
	Sessions   []string   `json:"sessions"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	Token      string     `json:"token,omitempty"`
}

func tokenView(t *store.APIToken) tokenJSON {
	v := tokenJSON{ID: t.ID, Name: t.Name, Restricted: t.Restricted, Sessions: t.Sessions, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt, ExpiresAt: t.ExpiresAt}
	if v.Sessions == nil {
		v.Sessions = []string{}
	}
	return v
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.Tokens().List(r.Context(), principal(r).User.ID)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	out := make([]tokenJSON, 0, len(list))
	for _, t := range list {
		out = append(out, tokenView(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var body struct {
		Name string `json:"name"`
		// Restricted limits the token to Sessions; without it Sessions must
		// be empty, so a list sent by mistake never makes a token for
		// everything.
		Restricted bool       `json:"restricted"`
		Sessions   []string   `json:"sessions"`
		ExpiresAt  *time.Time `json:"expires_at"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := strings.TrimSpace(body.Name)
	switch {
	case name == "" || len(name) > maxTokenName:
		writeErr(w, http.StatusBadRequest, "a token needs a name of at most 100 characters")
		return
	case body.Restricted && len(body.Sessions) == 0:
		writeErr(w, http.StatusBadRequest, "a restricted token needs at least one session")
		return
	case len(body.Sessions) > maxTokenSessions:
		writeErr(w, http.StatusBadRequest, "a token is limited to 100 sessions")
		return
	case !body.Restricted && len(body.Sessions) > 0:
		writeErr(w, http.StatusBadRequest, "sessions are only for a restricted token")
		return
	case body.ExpiresAt != nil && !body.ExpiresAt.After(time.Now()):
		writeErr(w, http.StatusBadRequest, "expires_at is in the past")
		return
	}
	// The caller's own sessions, under the id the store knows them by: that
	// spelling is what a request's {id} is compared with.
	var sessions []string
	for _, id := range body.Sessions {
		sess, err := s.Sessions.Get(r.Context(), p.User.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusBadRequest, "no such session: "+id)
			return
		}
		if err != nil {
			s.mapErr(w, err)
			return
		}
		if !slices.Contains(sessions, sess.ID) {
			sessions = append(sessions, sess.ID)
		}
	}
	existing, err := s.Store.Tokens().List(r.Context(), p.User.ID)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	if len(existing) >= maxTokens {
		writeErr(w, http.StatusBadRequest, "at most 50 tokens; revoke one you no longer use")
		return
	}
	token, hash, err := auth.NewAPIToken()
	if err != nil {
		s.mapErr(w, err)
		return
	}
	t := &store.APIToken{UserID: p.User.ID, Name: name, Hash: hash, Restricted: body.Restricted, Sessions: sessions, ExpiresAt: body.ExpiresAt}
	if err := s.Store.Tokens().Create(r.Context(), t); err != nil {
		s.mapErr(w, err)
		return
	}
	v := tokenView(t)
	v.Token = token
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.Tokens().Delete(r.Context(), principal(r).User.ID, r.PathValue("id")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- signing in with a token ----

// errBadToken is every reason a token is refused: unknown, revoked,
// expired, or its user is disabled. The caller is not told which.
var errBadToken = errors.New("invalid API token")

// tokenPrincipal loads the token with that hash and its user.
func (s *Server) tokenPrincipal(ctx context.Context, hash string) (*auth.Principal, error) {
	t, err := s.Store.Tokens().GetByHash(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errBadToken
	}
	if err != nil {
		return nil, err
	}
	if t.ExpiresAt != nil && !time.Now().Before(*t.ExpiresAt) {
		return nil, errBadToken
	}
	u, err := s.Store.Users().GetByID(ctx, t.UserID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errBadToken
	}
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, errBadToken
	}
	return &auth.Principal{User: u, Token: t}, nil
}

// tokenLogin authenticates a request by its bearer token; nil when it
// answered the request itself. Failures count against the address like
// failed logins do, under a key of their own as for webhooks: guessing
// tokens locks that address out of token requests, and nobody out of the
// login page.
func (s *Server) tokenLogin(w http.ResponseWriter, r *http.Request, token string) *auth.Principal {
	key := "token:" + auth.ClientIP(r)
	if !s.Limiter.Allowed(key) {
		writeErr(w, http.StatusTooManyRequests, "too many failed requests; try again later")
		return nil
	}
	err := errBadToken
	var p *auth.Principal
	if strings.HasPrefix(token, auth.TokenPrefix) {
		p, err = s.tokenPrincipal(r.Context(), auth.HashAPIToken(token))
	}
	if errors.Is(err, errBadToken) {
		s.Limiter.Fail(key)
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErr(w, http.StatusUnauthorized, err.Error())
		return nil
	}
	if err != nil {
		s.mapErr(w, err)
		return nil
	}
	// Last used, to the minute: not a write for every request.
	if now := time.Now(); p.Token.LastUsedAt == nil || now.Sub(*p.Token.LastUsedAt) > time.Minute {
		if err := s.Store.Tokens().Touch(r.Context(), p.Token.ID, now); err != nil {
			s.Log.Debug("record token use failed", "err", err)
		}
	}
	return p
}

// ---- what a token may call ----

// tokenAccess says which tokens may call a route.
type tokenAccess int

const (
	// tokenNone is a route for the browser only. It is the zero value: a
	// route that tokenRoutes does not list is closed to every token.
	tokenNone tokenAccess = iota
	// tokenUser is open to a token that is not restricted.
	tokenUser
	// tokenSession is open to every token; one restricted to sessions
	// reaches it for those sessions only.
	tokenSession
)

// tokenRoutes is what API tokens may call, by the pattern the route is
// registered with. Everything else needs a browser login, so a route added
// later is closed to tokens until it is listed here.
//
// Left out on purpose, for every token: the tokens themselves (a token must
// not mint or revoke tokens); changing accounts, the profile and the skill
// library, and save-login, which writes one (reading /me is enough to
// create a session; changing an account's base URL would send its key
// somewhere else); the terminal and its scrollback (a shell in the pod,
// where the session's credentials are plain environment variables); a new
// webhook secret for a routine; making, renaming and deleting plugins and
// their tokens (like API tokens, a token must not mint credentials); push
// subscriptions and presence, which belong to a browser.
var tokenRoutes = map[string]tokenAccess{
	// A token restricted to sessions shows them as a chat and drives them:
	// it sees them and their conversation, sends, edits and withdraws
	// messages, stops a turn, answers the agent's questions and starts and
	// stops the session. The three routes without {id} filter by the
	// token's sessions themselves.
	"GET /api/v1/auth/me":                           tokenSession,
	"GET /api/v1/sessions":                          tokenSession,
	"GET /api/v1/sessions/events":                   tokenSession,
	"GET /api/v1/sessions/{id}":                     tokenSession,
	"POST /api/v1/sessions/{id}/start":              tokenSession,
	"POST /api/v1/sessions/{id}/stop":               tokenSession,
	"GET /api/v1/sessions/{id}/items":               tokenSession,
	"GET /api/v1/sessions/{id}/files/{file}":        tokenSession,
	"POST /api/v1/sessions/{id}/inputs":             tokenSession,
	"PATCH /api/v1/sessions/{id}/inputs/{input}":    tokenSession,
	"DELETE /api/v1/sessions/{id}/inputs/{input}":   tokenSession,
	"POST /api/v1/sessions/{id}/inputs/{input}/now": tokenSession,
	"POST /api/v1/sessions/{id}/interrupt":          tokenSession,
	"POST /api/v1/sessions/{id}/requests/{request}": tokenSession,

	// A token that is not restricted also manages sessions, chats and
	// routines as its user does.
	"POST /api/v1/sessions":                          tokenUser,
	"POST /api/v1/sessions/{id}/duplicate":           tokenUser,
	"PATCH /api/v1/sessions/{id}":                    tokenUser,
	"DELETE /api/v1/sessions/{id}":                   tokenUser,
	"POST /api/v1/sessions/{id}/restart":             tokenUser,
	"POST /api/v1/sessions/{id}/restart-agent":       tokenUser,
	"GET /api/v1/sessions/{id}/events":               tokenUser,
	"GET /api/v1/sessions/{id}/logs":                 tokenUser,
	"POST /api/v1/sessions/{id}/background":          tokenUser,
	"POST /api/v1/sessions/{id}/read":                tokenUser,
	"POST /api/v1/sessions/{id}/model":               tokenUser,
	"GET /api/v1/sessions/{id}/memories":             tokenUser,
	"POST /api/v1/sessions/{id}/memories":            tokenUser,
	"PATCH /api/v1/sessions/{id}/memories/{memory}":  tokenUser,
	"DELETE /api/v1/sessions/{id}/memories/{memory}": tokenUser,
	"GET /api/v1/me/github/repos":                    tokenUser,
	"GET /api/v1/me/accounts":                        tokenUser,
	"GET /api/v1/me/profile":                         tokenUser,
	"GET /api/v1/me/skills":                          tokenUser,
	"GET /api/v1/chats":                              tokenUser,
	"POST /api/v1/chats":                             tokenUser,
	"GET /api/v1/chats/{id}":                         tokenUser,
	"PATCH /api/v1/chats/{id}":                       tokenUser,
	"DELETE /api/v1/chats/{id}":                      tokenUser,
	"POST /api/v1/chats/{id}/members":                tokenUser,
	"PATCH /api/v1/chats/{id}/members/{session}":     tokenUser,
	"DELETE /api/v1/chats/{id}/members/{session}":    tokenUser,
	"GET /api/v1/chats/{id}/messages":                tokenUser,
	"POST /api/v1/chats/{id}/messages":               tokenUser,
	"POST /api/v1/chats/{id}/read":                   tokenUser,
	"GET /api/v1/chats/{id}/attachments/{aid}":       tokenUser,
	"GET /api/v1/plugins":                            tokenUser,
	"GET /api/v1/plugins/{id}":                       tokenUser,
	"GET /api/v1/plugins/{id}/events":                tokenUser,
	"GET /api/v1/routines":                           tokenUser,
	"POST /api/v1/routines":                          tokenUser,
	"GET /api/v1/routines/calendar":                  tokenUser,
	"PATCH /api/v1/routines/{id}":                    tokenUser,
	"DELETE /api/v1/routines/{id}":                   tokenUser,
	"POST /api/v1/routines/{id}/run":                 tokenUser,
	"GET /api/v1/routines/{id}/runs":                 tokenUser,
	// Projects, and moving an agent into one: names of the owner's
	// projects are no business of a token restricted to sessions.
	"GET /api/v1/projects":                    tokenUser,
	"POST /api/v1/projects":                   tokenUser,
	"PATCH /api/v1/projects/{id}":             tokenUser,
	"DELETE /api/v1/projects/{id}":            tokenUser,
	"PUT /api/v1/sessions/{id}/project":       tokenUser,
	"PUT /api/v1/sessions/{id}/notifications": tokenUser,
	"POST /api/v1/sessions/{id}/ungroup":      tokenUser,
}

// restricted reports whether the request signed in with a token that is
// restricted to sessions.
func restricted(r *http.Request) bool {
	t := principal(r).Token
	return t != nil && t.Restricted
}

// tokenGate lets a request that signed in with a token through to the
// routes tokenRoutes opens to it, and to nothing else. A browser login
// passes untouched.
//
// It asks the mux itself which route the request goes to, so there is no
// second reading of the path that could disagree with the first. For a
// token restricted to sessions the request then goes through a mux that
// only knows the session routes. That mux picks the same pattern (it is the
// most specific one in both), binds {id} from it as the real one will, and
// checks it against the token's sessions before handing the request on.
func (s *Server) tokenGate(authed *http.ServeMux) http.Handler {
	scoped := http.NewServeMux()
	for pattern, access := range tokenRoutes {
		if access != tokenSession {
			continue
		}
		scoped.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			// Not one of its sessions: the same answer as for one that
			// does not exist.
			if strings.Contains(pattern, "{id}") && !slices.Contains(principal(r).Token.Sessions, r.PathValue("id")) {
				writeErr(w, http.StatusNotFound, "not found")
				return
			}
			authed.ServeHTTP(w, r)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := principal(r).Token
		if t == nil {
			authed.ServeHTTP(w, r)
			return
		}
		_, pattern := authed.Handler(r)
		access := tokenRoutes[pattern]
		switch {
		case access == tokenNone:
			writeErr(w, http.StatusForbidden, "this route is not open to API tokens")
		case !t.Restricted:
			authed.ServeHTTP(w, r)
		case access != tokenSession:
			writeErr(w, http.StatusForbidden, "this API token is restricted to its sessions")
		default:
			scoped.ServeHTTP(w, r)
		}
	})
}

// sessionView is the session as the caller may see it. A token restricted
// to sessions drives them, it does not configure them: it does not get
// their environment variables, which often hold keys.
func (s *Server) sessionView(r *http.Request, sess *store.Session) session.View {
	v := s.Sessions.View(sess)
	if restricted(r) {
		restrictView(principal(r).Token, &v)
	}
	return v
}

// restrictView trims a session's view for a token restricted to sessions:
// no environment, and the duplicate family only when its origin is one of
// the token's sessions too (any other id names a session it must not know
// of).
func restrictView(t *store.APIToken, v *session.View) {
	v.Env = map[string]string{}
	if v.OriginID != nil && !slices.Contains(t.Sessions, *v.OriginID) {
		v.OriginID = nil
	}
}

// tokenEvent is ev as a token restricted to sessions may see it: the
// events of its sessions and their conversations, and no others (chats, or
// a kind of event added later).
func tokenEvent(t *store.APIToken, ev session.Event) (session.Event, bool) {
	switch ev.Type {
	case "session", "deleted", "item", "substeps":
	default:
		return ev, false
	}
	if !slices.Contains(t.Sessions, ev.ID) {
		return ev, false
	}
	if ev.Session != nil {
		v := *ev.Session
		restrictView(t, &v)
		ev.Session = &v
	}
	return ev, true
}
