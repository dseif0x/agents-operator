package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/dseif0x/agents-operator/internal/auth"
)

func TestChatsAPI(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	resp, sess := e.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "impl", "agent": "claude", "persona": "You implement."}, "hub.test")
	if resp.StatusCode != http.StatusCreated || sess["handle"] == "" || sess["persona"] != "You implement." {
		t.Fatalf("session = %d %v", resp.StatusCode, sess)
	}
	sid, handle := sess["id"].(string), sess["handle"].(string)

	resp, chat := e.do(t, http.MethodPost, "/api/v1/chats", map[string]any{"name": "launch", "members": []string{sid}}, "hub.test")
	if resp.StatusCode != http.StatusCreated || len(chat["members"].([]any)) != 1 {
		t.Fatalf("chat = %d %v", resp.StatusCode, chat)
	}
	cid := chat["id"].(string)

	resp, msg := e.do(t, http.MethodPost, "/api/v1/chats/"+cid+"/messages", map[string]any{"text": "hi @" + handle}, "hub.test")
	if resp.StatusCode != http.StatusCreated || msg["deliveries"].(map[string]any)[sid] != "queued" {
		t.Fatalf("message = %d %v", resp.StatusCode, msg)
	}

	// An image, as multipart.
	var img bytes.Buffer
	_ = png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 1, 1)))
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("text", "screenshot")
	fw, _ := mw.CreateFormFile("images", "shot.png")
	_, _ = fw.Write(img.Bytes())
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/chats/"+cid+"/messages", &body)
	req.Host = "hub.test"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(auth.CSRFHeader, e.csrf)
	r2, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if r2.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(r2.Body)
		t.Fatalf("upload = %d %s", r2.StatusCode, b)
	}
	_ = r2.Body.Close()

	resp, list := e.do(t, http.MethodGet, "/api/v1/chats/"+cid+"/messages", nil, "hub.test")
	msgs := list["messages"].([]any)
	if resp.StatusCode != http.StatusOK || len(msgs) != 2 {
		t.Fatalf("messages = %d %v", resp.StatusCode, list)
	}
	att := msgs[1].(map[string]any)["attachments"].([]any)[0].(map[string]any)
	ireq, _ := http.NewRequest(http.MethodGet, e.srv.URL+att["url"].(string), nil)
	ireq.Host = "hub.test"
	ir, err := e.client.Do(ireq)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(ir.Body)
	_ = ir.Body.Close()
	if ir.StatusCode != http.StatusOK || ir.Header.Get("Content-Type") != "image/png" || ir.Header.Get("X-Content-Type-Options") != "nosniff" || !bytes.Equal(got, img.Bytes()) {
		t.Fatalf("image = %d %v", ir.StatusCode, ir.Header)
	}

	// Any other file is a download, never rendered.
	body.Reset()
	mw = multipart.NewWriter(&body)
	_ = mw.WriteField("text", "page")
	fw, _ = mw.CreateFormFile("files", "évil page.html")
	_, _ = fw.Write([]byte("<html><script>alert(1)</script></html>"))
	_ = mw.Close()
	req, _ = http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/chats/"+cid+"/messages", &body)
	req.Host = "hub.test"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(auth.CSRFHeader, e.csrf)
	r3, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var fm map[string]any
	_ = json.NewDecoder(r3.Body).Decode(&fm)
	_ = r3.Body.Close()
	if r3.StatusCode != http.StatusCreated {
		t.Fatalf("file upload = %d %v", r3.StatusCode, fm)
	}
	freq, _ := http.NewRequest(http.MethodGet, e.srv.URL+fm["attachments"].([]any)[0].(map[string]any)["url"].(string), nil)
	freq.Host = "hub.test"
	fr, err := e.client.Do(freq)
	if err != nil {
		t.Fatal(err)
	}
	_ = fr.Body.Close()
	if fr.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(fr.Header.Get("Content-Disposition"), "attachment;") || !strings.Contains(fr.Header.Get("Content-Disposition"), "filename*=utf-8''%C3%A9vil%20page.html") {
		t.Fatalf("file download headers = %v", fr.Header)
	}

	// Rename, mute a member, read marker, list, delete.
	if resp, c := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid, map[string]any{"name": "launch-2", "description": "ship"}, "hub.test"); resp.StatusCode != http.StatusOK || c["name"] != "launch-2" {
		t.Fatalf("patch = %d %v", resp.StatusCode, c)
	}
	if resp, c := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid+"/members/"+sid, map[string]any{"muted": true}, "hub.test"); resp.StatusCode != http.StatusOK || !c["members"].([]any)[0].(map[string]any)["muted"].(bool) {
		t.Fatalf("mute = %d %v", resp.StatusCode, c)
	}
	if resp, _ := e.do(t, http.MethodPost, "/api/v1/chats/"+cid+"/read", map[string]any{"last_id": 2}, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("read = %d", resp.StatusCode)
	}
	if resp, l := e.do(t, http.MethodGet, "/api/v1/chats", nil, "hub.test"); resp.StatusCode != http.StatusOK || len(l["chats"].([]any)) != 1 {
		t.Fatalf("list = %d %v", resp.StatusCode, l)
	}
	if resp, _ := e.do(t, http.MethodGet, "/api/v1/chats/nope", nil, "hub.test"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing chat = %d", resp.StatusCode)
	}
	if resp, _ := e.do(t, http.MethodDelete, "/api/v1/chats/"+cid, nil, "hub.test"); resp.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d", resp.StatusCode)
	}
}

func TestNotificationsAPI(t *testing.T) {
	e := newEnv(t)
	e.login(t)
	// Sessions: on unless turned off, at creation or by an edit; an edit
	// that does not mention them keeps what is set.
	resp, loud := e.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "loud", "agent": "claude"}, "hub.test")
	if resp.StatusCode != http.StatusCreated || loud["notifications"] != true {
		t.Fatalf("create = %d %v", resp.StatusCode, loud)
	}
	resp, quiet := e.do(t, http.MethodPost, "/api/v1/sessions", map[string]any{"name": "quiet", "agent": "claude", "notifications": false}, "hub.test")
	if resp.StatusCode != http.StatusCreated || quiet["notifications"] != false {
		t.Fatalf("create without notifications = %d %v", resp.StatusCode, quiet)
	}
	sid := quiet["id"].(string)
	if resp, s := e.do(t, http.MethodPatch, "/api/v1/sessions/"+sid, map[string]any{"name": "quiet-2"}, "hub.test"); resp.StatusCode != http.StatusOK || s["name"] != "quiet-2" || s["notifications"] != false {
		t.Fatalf("edit that keeps them off = %d %v", resp.StatusCode, s)
	}
	if resp, s := e.do(t, http.MethodPatch, "/api/v1/sessions/"+sid, map[string]any{"name": "quiet-2", "notifications": true}, "hub.test"); resp.StatusCode != http.StatusOK || s["notifications"] != true {
		t.Fatalf("turned on = %d %v", resp.StatusCode, s)
	}
	if resp, s := e.do(t, http.MethodPatch, "/api/v1/sessions/"+loud["id"].(string), map[string]any{"name": "loud", "notifications": false}, "hub.test"); resp.StatusCode != http.StatusOK || s["notifications"] != false {
		t.Fatalf("turned off = %d %v", resp.StatusCode, s)
	}
	if resp, s := e.do(t, http.MethodGet, "/api/v1/sessions/"+loud["id"].(string), nil, "hub.test"); resp.StatusCode != http.StatusOK || s["notifications"] != false {
		t.Fatalf("get = %d %v", resp.StatusCode, s)
	}
	if resp, _ := e.do(t, http.MethodPatch, "/api/v1/sessions/"+sid, map[string]any{"name": "quiet-2", "notifications": "no"}, "hub.test"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("not a boolean = %d", resp.StatusCode)
	}

	// Chats the same.
	resp, chat := e.do(t, http.MethodPost, "/api/v1/chats", map[string]any{"name": "launch", "members": []string{sid}}, "hub.test")
	if resp.StatusCode != http.StatusCreated || chat["notifications"] != true {
		t.Fatalf("chat = %d %v", resp.StatusCode, chat)
	}
	cid := chat["id"].(string)
	if resp, c := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid, map[string]any{"notifications": false}, "hub.test"); resp.StatusCode != http.StatusOK || c["notifications"] != false || c["muted"] != false {
		t.Fatalf("chat turned off = %d %v", resp.StatusCode, c)
	}
	if resp, c := e.do(t, http.MethodPatch, "/api/v1/chats/"+cid, map[string]any{"name": "launch-2", "muted": true}, "hub.test"); resp.StatusCode != http.StatusOK || c["notifications"] != false || c["muted"] != true {
		t.Fatalf("chat change that keeps them off = %d %v", resp.StatusCode, c)
	}
	if resp, c := e.do(t, http.MethodGet, "/api/v1/chats/"+cid, nil, "hub.test"); resp.StatusCode != http.StatusOK || c["notifications"] != false {
		t.Fatalf("chat get = %d %v", resp.StatusCode, c)
	}
	if resp, c := e.do(t, http.MethodPost, "/api/v1/chats", map[string]any{"name": "quiet", "notifications": false}, "hub.test"); resp.StatusCode != http.StatusCreated || c["notifications"] != false {
		t.Fatalf("chat created without notifications = %d %v", resp.StatusCode, c)
	}
}
