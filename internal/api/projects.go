package api

import (
	"net/http"

	"github.com/dseif0x/agents-operator/internal/session"
)

// ---- projects ----
//
// Folders for the owner's agents and chats (docs/design/projects.md).
// Every route here is for the owner and unrestricted tokens only.

func (s *Server) projectRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/projects", s.listProjects)
	mux.HandleFunc("POST /api/v1/projects", s.createProject)
	mux.HandleFunc("PATCH /api/v1/projects/{id}", s.updateProject)
	mux.HandleFunc("DELETE /api/v1/projects/{id}", s.deleteProject)
	mux.HandleFunc("PUT /api/v1/sessions/{id}/project", s.setSessionProject)
	mux.HandleFunc("PUT /api/v1/sessions/{id}/notifications", s.setSessionNotifications)
	mux.HandleFunc("POST /api/v1/sessions/{id}/read", s.markSessionRead)
	mux.HandleFunc("POST /api/v1/sessions/{id}/ungroup", s.ungroupSession)
}

// setSessionNotifications: {"notifications": true|false}, only that setting
// (PATCH /sessions/{id} replaces all of them).
func (s *Server) setSessionNotifications(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Notifications *bool `json:"notifications"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.Notifications == nil {
		writeErr(w, http.StatusBadRequest, "notifications (true or false) is required")
		return
	}
	sess, err := s.Sessions.SetSessionNotifications(r.Context(), principal(r).User, r.PathValue("id"), *in.Notifications)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Sessions.View(sess))
}

// markSessionRead: the owner has the session on screen.
func (s *Server) markSessionRead(w http.ResponseWriter, r *http.Request) {
	sess, err := s.Sessions.MarkSessionRead(r.Context(), principal(r).User, r.PathValue("id"))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Sessions.View(sess))
}

// ungroupSession dissolves the cosmetic duplicate group a session is in: it
// clears OriginID on the whole family so each session stands on its own.
func (s *Server) ungroupSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.Sessions.UngroupSession(r.Context(), principal(r).User, r.PathValue("id"))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Sessions.View(sess))
}

type projectBody struct {
	Name string `json:"name"`
	// ParentID is the project to put it in; "" is the top level.
	ParentID *string `json:"parent_id"`
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	list, err := s.Sessions.ListProjects(r.Context(), principal(r).User)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": list})
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	var body projectBody
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	parent := ""
	if body.ParentID != nil {
		parent = *body.ParentID
	}
	p, err := s.Sessions.CreateProjectIn(r.Context(), principal(r).User, parent, body.Name)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

// updateProject renames a project ({"name"}) or moves it with all that is in
// it ({"parent_id"}, "" for the top level).
func (s *Server) updateProject(w http.ResponseWriter, r *http.Request) {
	var body projectBody
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if body.ParentID != nil && body.Name != "" {
		writeErr(w, http.StatusBadRequest, "rename and move a project in separate requests")
		return
	}
	var p *session.ProjectView
	var err error
	if body.ParentID != nil {
		p, err = s.Sessions.MoveProject(r.Context(), principal(r).User, r.PathValue("id"), *body.ParentID)
	} else {
		p, err = s.Sessions.RenameProject(r.Context(), principal(r).User, r.PathValue("id"), body.Name)
	}
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// deleteProject dissolves a project: what is in it moves up a level.
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.DeleteProject(r.Context(), principal(r).User, r.PathValue("id")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// setSessionProject moves an agent: {"project_id": "…"}, null or "" for
// none. Unlike PATCH /sessions/{id} it changes nothing else.
func (s *Server) setSessionProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID *string `json:"project_id"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	project := ""
	if body.ProjectID != nil {
		project = *body.ProjectID
	}
	sess, err := s.Sessions.SetSessionProject(r.Context(), principal(r).User, r.PathValue("id"), project)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.Sessions.View(sess))
}
