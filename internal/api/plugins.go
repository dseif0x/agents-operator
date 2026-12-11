package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/dseif0x/agents-operator/internal/auth"
	"github.com/dseif0x/agents-operator/internal/session"
	"github.com/dseif0x/agents-operator/internal/store"
)

// ---- plugins (docs/PLUGINS.md) ----

// maxPluginEventsBody: 100 events of up to 64 KiB text and 64 KiB data each.
const maxPluginEventsBody = 16 << 20

// pluginRoutes are the owner's side of plugins (behind the login).
func (s *Server) pluginRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/plugins", s.listPlugins)
	mux.HandleFunc("POST /api/v1/plugins", s.createPlugin)
	mux.HandleFunc("GET /api/v1/plugins/{id}", s.getPlugin)
	mux.HandleFunc("PATCH /api/v1/plugins/{id}", s.renamePlugin)
	mux.HandleFunc("DELETE /api/v1/plugins/{id}", s.deletePlugin)
	mux.HandleFunc("POST /api/v1/plugins/{id}/token", s.rotatePluginToken)
	mux.HandleFunc("GET /api/v1/plugins/{id}/events", s.pluginEvents)
}

// pluginAPIRoutes are the plugin's side: signed in with the plugin token,
// not a login.
func (s *Server) pluginAPIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /api/v1/plugin/manifest", s.pluginManifest)
	mux.HandleFunc("POST /api/v1/plugin/events", s.pluginPostEvents)
	mux.HandleFunc("GET /api/v1/plugin/self", s.pluginSelf)
}

func (s *Server) listPlugins(w http.ResponseWriter, r *http.Request) {
	ps, err := s.Sessions.ListPlugins(r.Context(), principal(r).User)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"plugins": ps})
}

func (s *Server) createPlugin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := s.Sessions.CreatePlugin(r.Context(), principal(r).User, in.Name)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

func (s *Server) getPlugin(w http.ResponseWriter, r *http.Request) {
	v, err := s.Sessions.GetPlugin(r.Context(), principal(r).User, r.PathValue("id"))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) renamePlugin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	v, err := s.Sessions.RenamePlugin(r.Context(), principal(r).User, r.PathValue("id"), in.Name)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) deletePlugin(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.DeletePlugin(r.Context(), principal(r).User, r.PathValue("id")); err != nil {
		s.mapErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotatePluginToken(w http.ResponseWriter, r *http.Request) {
	v, err := s.Sessions.RotatePluginToken(r.Context(), principal(r).User, r.PathValue("id"))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) pluginEvents(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	evs, err := s.Sessions.PluginEvents(r.Context(), principal(r).User, r.PathValue("id"), limit)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": evs})
}

// pluginAuth finds the plugin of the request's bearer token. Failed tokens
// count towards the client's rate limit, like failed webhook signatures.
func (s *Server) pluginAuth(w http.ResponseWriter, r *http.Request) (*store.Plugin, bool) {
	ip := auth.ClientIP(r)
	if s.Limiter != nil && !s.Limiter.Allowed("plugin:"+ip) {
		writeErr(w, http.StatusTooManyRequests, "too many failed requests; try again later")
		return nil, false
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p, err := s.Sessions.PluginByToken(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, session.ErrPluginAuth) {
		if s.Limiter != nil {
			s.Limiter.Fail("plugin:" + ip)
		}
		writeErr(w, http.StatusUnauthorized, "unknown plugin token")
		return nil, false
	}
	if err != nil {
		s.mapErr(w, err)
		return nil, false
	}
	return p, true
}

func (s *Server) pluginManifest(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pluginAuth(w, r)
	if !ok {
		return
	}
	var m session.PluginManifest
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		writeErr(w, http.StatusRequestEntityTooLarge, "the manifest is limited to 1 MiB")
		return
	}
	if err := json.Unmarshal(body, &m); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	p, err = s.Sessions.RegisterPlugin(r.Context(), p, m)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Sessions.PluginSelf(r.Context(), p))
}

func (s *Server) pluginPostEvents(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pluginAuth(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxPluginEventsBody+1))
	if err != nil || len(body) > maxPluginEventsBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "the body is limited to 16 MiB")
		return
	}
	// One event, or {"events": [...]}. Unknown fields are allowed: a newer
	// plugin may send more than this hub knows.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(body, &probe); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	var events []session.PluginEventInput
	if raw, ok := probe["events"]; ok {
		if err := json.Unmarshal(raw, &events); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid events: "+err.Error())
			return
		}
	} else {
		var one session.PluginEventInput
		if err := json.Unmarshal(body, &one); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid event: "+err.Error())
			return
		}
		events = []session.PluginEventInput{one}
	}
	accepted, dups, err := s.Sessions.ReceivePluginEvents(r.Context(), p, events)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"accepted": accepted, "duplicates": dups})
}

func (s *Server) pluginSelf(w http.ResponseWriter, r *http.Request) {
	p, ok := s.pluginAuth(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.Sessions.PluginSelf(r.Context(), p))
}
