package api

import (
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/session"
	"github.com/dseif0x/agents-operator/internal/store"
)

// ---- conversations (docs/design/conversations.md) ----

func (s *Server) conversationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/sessions/{id}/items", s.conversationItems)
	mux.HandleFunc("POST /api/v1/sessions/{id}/inputs", s.sendInput)
	mux.HandleFunc("PATCH /api/v1/sessions/{id}/inputs/{input}", s.editInput)
	mux.HandleFunc("DELETE /api/v1/sessions/{id}/inputs/{input}", s.cancelInput)
	mux.HandleFunc("POST /api/v1/sessions/{id}/inputs/{input}/now", s.sendNow)
	mux.HandleFunc("GET /api/v1/sessions/{id}/files/{file}", s.inputFile)
	mux.HandleFunc("POST /api/v1/sessions/{id}/interrupt", s.interrupt)
	mux.HandleFunc("POST /api/v1/sessions/{id}/background", s.background)
	mux.HandleFunc("POST /api/v1/sessions/{id}/requests/{request}", s.answerRequest)
	mux.HandleFunc("POST /api/v1/sessions/{id}/model", s.setModel)
	mux.HandleFunc("GET /api/v1/sessions/{id}/memories", s.listMemories)
	mux.HandleFunc("POST /api/v1/sessions/{id}/memories", s.addMemory)
	mux.HandleFunc("PATCH /api/v1/sessions/{id}/memories/{memory}", s.updateMemory)
	mux.HandleFunc("DELETE /api/v1/sessions/{id}/memories/{memory}", s.deleteMemory)
}

func (s *Server) listMemories(w http.ResponseWriter, r *http.Request) {
	ms, err := s.Sessions.ListMemories(r.Context(), principal(r).User, r.PathValue("id"))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": ms})
}

func (s *Server) addMemory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	m, err := s.Sessions.AddMemory(r.Context(), principal(r).User, r.PathValue("id"), body.Text)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) updateMemory(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	m, err := s.Sessions.UpdateMemory(r.Context(), principal(r).User, r.PathValue("id"), r.PathValue("memory"), body.Text)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) deleteMemory(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.DeleteMemory(r.Context(), principal(r).User, r.PathValue("id"), r.PathValue("memory")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) answerRequest(w http.ResponseWriter, r *http.Request) {
	var body runner.ConvoResponse
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	it, err := s.Sessions.AnswerRequest(r.Context(), principal(r).User, r.PathValue("id"), r.PathValue("request"), body)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

func (s *Server) setModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model string `json:"model"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.Sessions.SetModel(r.Context(), principal(r).User, r.PathValue("id"), body.Model); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) conversationItems(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("view") == "chat" {
		s.chatItems(w, r)
		return
	}
	if turn := r.URL.Query().Get("turn"); turn != "" {
		items, err := s.Sessions.TurnItems(r.Context(), principal(r).User.ID, r.PathValue("id"), turn)
		if err != nil {
			s.mapErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.Sessions.Items(r.Context(), principal(r).User.ID, r.PathValue("id"), before, limit)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// chatItems serves the conversation as the chat shows it: a page counted in
// messages, or what is behind one of its rows (?turn, ?parent, ?key).
func (s *Server) chatItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	owner, id := principal(r).User.ID, r.PathValue("id")
	var items []*store.ConvItem
	var more bool
	var err error
	switch {
	case q.Get("key") != "":
		var it *store.ConvItem
		if it, err = s.Sessions.Item(r.Context(), owner, id, q.Get("key")); err == nil {
			items = []*store.ConvItem{it}
		}
	case q.Get("parent") != "":
		items, err = s.Sessions.SubAgentItems(r.Context(), owner, id, q.Get("parent"))
	case q.Get("turn") != "":
		items, err = s.Sessions.ChatTurn(r.Context(), owner, id, q.Get("turn"))
	default:
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		items, more, err = s.Sessions.ChatItems(r.Context(), owner, id, before, limit)
	}
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "has_more": more})
}

func (s *Server) sendInput(w http.ResponseWriter, r *http.Request) {
	var text string
	var files []session.ChatFile
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct == "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, int64(session.MaxChatFiles)*session.MaxChatFileBytes+session.MaxInputText+1<<20)
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid upload: "+err.Error())
			return
		}
		defer func() { _ = r.MultipartForm.RemoveAll() }()
		text = r.FormValue("text")
		for _, fh := range r.MultipartForm.File["files"] {
			if fh.Size > session.MaxChatFileBytes {
				writeErr(w, http.StatusBadRequest, "files are limited to 10 MiB")
				return
			}
			f, err := fh.Open()
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid upload")
				return
			}
			data, err := io.ReadAll(io.LimitReader(f, session.MaxChatFileBytes+1))
			_ = f.Close()
			if err != nil {
				writeErr(w, http.StatusBadRequest, "invalid upload")
				return
			}
			files = append(files, session.ChatFile{Name: fh.Filename, Data: data})
		}
	} else {
		var body struct {
			Text string `json:"text"`
		}
		if err := decode(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		text = body.Text
	}
	it, err := s.Sessions.SendInput(r.Context(), principal(r).User, r.PathValue("id"), text, files)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, it)
}

func (s *Server) editInput(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	it, err := s.Sessions.EditInput(r.Context(), principal(r).User, r.PathValue("id"), r.PathValue("input"), body.Text)
	if err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

func (s *Server) cancelInput(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.CancelInput(r.Context(), principal(r).User, r.PathValue("id"), r.PathValue("input")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) sendNow(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.SendNow(r.Context(), principal(r).User, r.PathValue("id"), r.PathValue("input")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) background(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.Background(r.Context(), principal(r).User, r.PathValue("id")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) interrupt(w http.ResponseWriter, r *http.Request) {
	if err := s.Sessions.Interrupt(r.Context(), principal(r).User, r.PathValue("id")); err != nil {
		s.mapErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) inputFile(w http.ResponseWriter, r *http.Request) {
	f, read, err := s.Sessions.OwnerFileInfo(r.Context(), principal(r).User.ID, r.PathValue("id"), r.PathValue("file"))
	if err != nil {
		s.mapErr(w, err)
		return
	}
	serveStoredRange(w, r, f.Name, f.ContentType, int64(f.Size), read)
}
