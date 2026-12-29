package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dseif0x/agents-operator/internal/store"
)

func TestProjects(t *testing.T) {
	e := newEnv(t)
	e.login(t)

	resp, body := e.do(t, http.MethodPost, "/api/v1/projects", map[string]any{"name": "Website"}, "hub.test")
	if resp.StatusCode != http.StatusCreated || body["name"] != "Website" || body["id"] == "" {
		t.Fatalf("create = %d %v", resp.StatusCode, body)
	}
	web := body["id"].(string)
	for _, bad := range []any{map[string]any{"name": "website"}, map[string]any{"name": " "}, map[string]any{"bogus": 1}} {
		if resp, body := e.do(t, http.MethodPost, "/api/v1/projects", bad, "hub.test"); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("create %v = %d %v", bad, resp.StatusCode, body)
		}
	}
	_, body = e.do(t, http.MethodPost, "/api/v1/projects", map[string]any{"name": "home"}, "hub.test")
	home := body["id"].(string)
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/projects/"+home, map[string]any{"name": "Home"}, "hub.test"); resp.StatusCode != http.StatusOK || body["name"] != "Home" {
		t.Fatalf("rename = %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, http.MethodPatch, "/api/v1/projects/"+store.NewID(), map[string]any{"name": "x"}, "hub.test"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("rename a missing project = %d", resp.StatusCode)
	}
	// Nested: created inside another, moved out by PATCH, one change at a time.
	resp, body = e.do(t, http.MethodPost, "/api/v1/projects", map[string]any{"name": "inner", "parent_id": home}, "hub.test")
	inner, _ := body["id"].(string)
	if resp.StatusCode != http.StatusCreated || body["parent_id"] != home {
		t.Fatalf("create inside = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/projects/"+home, map[string]any{"parent_id": inner}, "hub.test"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("move into its own = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/projects/"+inner, map[string]any{"name": "x", "parent_id": ""}, "hub.test"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("rename and move = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/projects/"+inner, map[string]any{"parent_id": ""}, "hub.test"); resp.StatusCode != http.StatusOK || body["parent_id"] != nil {
		t.Fatalf("move to the top = %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/projects/"+inner, nil, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete inner = %d", resp.StatusCode)
	}
	resp, body = e.do(t, http.MethodGet, "/api/v1/projects", nil, "hub.test")
	if list, _ := body["projects"].([]any); resp.StatusCode != http.StatusOK || len(list) != 2 || list[0].(map[string]any)["name"] != "Home" {
		t.Fatalf("list = %d %v", resp.StatusCode, body)
	}

	// An agent created in a project; the settings PATCH leaves the project
	// alone, the PUT moves it.
	resp, body = e.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "one", "agent": "claude", "project_id": web}, "hub.test")
	if resp.StatusCode != http.StatusCreated || body["project_id"] != web {
		t.Fatalf("create in a project = %d %v", resp.StatusCode, body)
	}
	sid := body["id"].(string)
	if resp, body := e.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "two", "agent": "claude", "project_id": store.NewID()}, "hub.test"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create in a missing project = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/sessions/"+sid, map[string]any{"name": "one", "project_id": home}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != web {
		t.Fatalf("PATCH with a project_id = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/project", map[string]any{"project_id": home}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != home || body["name"] != "one" {
		t.Fatalf("move = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/project", map[string]any{"project_id": "nonsense"}, "hub.test"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("move into a missing project = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/notifications", map[string]any{"notifications": false}, "hub.test"); resp.StatusCode != http.StatusOK || body["notifications"] != false || body["project_id"] != home {
		t.Fatalf("notifications off = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/notifications", map[string]any{"notifications": true}, "hub.test"); resp.StatusCode != http.StatusOK || body["notifications"] != true {
		t.Fatalf("notifications on = %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/notifications", map[string]any{}, "hub.test"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("notifications missing = %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, http.MethodPut, "/api/v1/sessions/"+store.NewID()+"/project", map[string]any{"project_id": home}, "hub.test"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("move a missing session = %d", resp.StatusCode)
	}
	if resp, body := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/project", map[string]any{"project_id": nil}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != nil {
		t.Fatalf("out of the project = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPut, "/api/v1/sessions/"+sid+"/project", map[string]any{"project_id": web}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != web {
		t.Fatalf("back in = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPost, "/api/v1/sessions/"+sid+"/duplicate", nil, "hub.test"); resp.StatusCode != http.StatusCreated || body["project_id"] != web {
		t.Fatalf("duplicate = %d %v", resp.StatusCode, body)
	}

	// Chats: in a project from the start, moved with the PATCH.
	resp, body = e.do(t, http.MethodPost, "/api/v1/chats", map[string]any{"name": "room", "members": []string{sid}, "project_id": home}, "hub.test")
	if resp.StatusCode != http.StatusCreated || body["project_id"] != home {
		t.Fatalf("chat in a project = %d %v", resp.StatusCode, body)
	}
	cid := body["id"].(string)
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid, map[string]any{"project_id": web}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != web {
		t.Fatalf("move the chat = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid, map[string]any{"project_id": ""}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != nil {
		t.Fatalf("chat out of its project = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid, map[string]any{"project_id": home}, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != home {
		t.Fatalf("chat into home = %d %v", resp.StatusCode, body)
	}

	// Dissolving a project keeps what was in it.
	if resp, body := e.do(t, http.MethodDelete, "/api/v1/projects/"+home, nil, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d %v", resp.StatusCode, body)
	}
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/projects/"+home, nil, "hub.test"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete twice = %d", resp.StatusCode)
	}
	if resp, body := e.do(t, http.MethodGet, "/api/v1/chats/"+cid, nil, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != nil {
		t.Fatalf("chat after its project went = %d %v", resp.StatusCode, body)
	}
	if resp, body := e.do(t, http.MethodGet, "/api/v1/sessions/"+sid, nil, "hub.test"); resp.StatusCode != http.StatusOK || body["project_id"] != web {
		t.Fatalf("agent of another project = %d %v", resp.StatusCode, body)
	}
}

// A token restricted to sessions sees the project_id of its sessions and
// nothing else of projects; one for everything manages them.
func TestProjectsAndTokens(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	p, err := e.api.Sessions.CreateProject(ctx, e.admin(t), "secret-plan")
	if err != nil {
		t.Fatal(err)
	}
	mine := e.newSession(t, "mine")
	if _, err := e.api.Sessions.SetSessionProject(ctx, e.admin(t), mine, p.ID); err != nil {
		t.Fatal(err)
	}
	restrictedToken, _ := e.newToken(t, "dashboard", mine)
	resp, raw := e.asToken(t, restrictedToken, http.MethodGet, "/api/v1/sessions/"+mine, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"project_id":"`+p.ID+`"`) || strings.Contains(raw, "secret-plan") {
		t.Fatalf("its session = %d %s", resp.StatusCode, raw)
	}
	for _, c := range []call{
		{method: http.MethodGet, path: "/api/v1/projects"},
		{method: http.MethodPost, path: "/api/v1/projects", body: map[string]any{"name": "x"}},
		{method: http.MethodPatch, path: "/api/v1/projects/" + p.ID, body: map[string]any{"name": "x"}},
		{method: http.MethodDelete, path: "/api/v1/projects/" + p.ID},
		{method: http.MethodPut, path: "/api/v1/sessions/" + mine + "/project", body: map[string]any{"project_id": nil}},
	} {
		if resp, raw := e.asToken(t, restrictedToken, c.method, c.path, c.body); resp.StatusCode != http.StatusForbidden || strings.Contains(raw, "secret-plan") {
			t.Errorf("%s %s = %d %s, want 403", c.method, c.path, resp.StatusCode, raw)
		}
	}
	if s, _ := e.store.Sessions().Get(ctx, mine); s.ProjectID != p.ID {
		t.Fatalf("a refused move moved it: %+v", s)
	}

	all, _ := e.newToken(t, "script")
	for _, c := range []call{
		{http.MethodGet, "/api/v1/projects", nil, http.StatusOK},
		{http.MethodPost, "/api/v1/projects", map[string]any{"name": "by token"}, http.StatusCreated},
		{http.MethodPatch, "/api/v1/projects/" + p.ID, map[string]any{"name": "renamed"}, http.StatusOK},
		{http.MethodPut, "/api/v1/sessions/" + mine + "/project", map[string]any{"project_id": nil}, http.StatusOK},
		{http.MethodDelete, "/api/v1/projects/" + p.ID, nil, http.StatusOK},
	} {
		if resp, raw := e.asToken(t, all, c.method, c.path, c.body); resp.StatusCode != c.want {
			t.Errorf("%s %s = %d %s, want %d", c.method, c.path, resp.StatusCode, raw, c.want)
		}
	}
}

// The project event reaches the browser and unrestricted tokens only.
func TestProjectEvents(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	ctx := context.Background()
	mine := e.newSession(t, "mine")
	restrictedToken, _ := e.newToken(t, "dashboard", mine)
	all, _ := e.newToken(t, "script")
	scoped, everything := e.stream(t, restrictedToken), e.stream(t, all)
	scoped.waitFor(t, ": connected")
	everything.waitFor(t, ": connected")
	time.Sleep(100 * time.Millisecond) // the subscriptions

	admin := e.admin(t)
	p, err := e.api.Sessions.CreateProject(ctx, admin, "secret-plan")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.api.Sessions.DeleteProject(ctx, admin, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.api.Sessions.Stop(ctx, admin, mine); err != nil {
		t.Fatal(err)
	}
	everything.waitFor(t, `"state":"stopping"`)
	for _, want := range []string{"event: project\n", `"name":"secret-plan"`, `data: {"type":"project","id":"` + p.ID + `"}`} {
		if !strings.Contains(everything.text(), want) {
			t.Errorf("the stream of a token for everything lacks %q", want)
		}
	}
	scoped.waitFor(t, `"state":"stopping"`)
	if got := scoped.text(); strings.Contains(got, "event: project") || strings.Contains(got, "secret-plan") || strings.Contains(got, p.ID) {
		t.Errorf("the stream of a restricted token has project events: %q", got)
	}
}
