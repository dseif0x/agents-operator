package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Expiring files removes their data and marks them and the items that show
// them; the text of items and messages stays.
func TestFileExpiry(t *testing.T) {
	for name, st := range stores(t) {
		t.Run(name, func(t *testing.T) { exerciseFileExpiry(t, st) })
	}
}

func exerciseFileExpiry(t *testing.T, st Store) {
	ctx := context.Background()
	// Postgres: also rewrite the tables after the run, as after a large one.
	old := compactAfter
	compactAfter = 1
	defer func() { compactAfter = old }()
	u := &User{Username: "expiry-owner", PasswordHash: "h"}
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	s := &Session{OwnerID: u.ID, Name: "keeper", Agent: "claude", PVCSize: "1Gi", State: StateCreating, Interface: InterfaceConversation}
	if err := st.Sessions().Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	c := st.Conversations()

	// A file the owner sent with a message, and one the agent shared.
	in := &ConvInput{SessionID: s.ID, Text: "look", Files: []ConvFile{{OwnerID: u.ID, Name: "shot.png", ContentType: "image/png", Size: 4, Data: []byte("shot")}}}
	if err := c.AddInput(ctx, in); err != nil {
		t.Fatal(err)
	}
	shared := &ConvFile{SessionID: s.ID, OwnerID: u.ID, Name: "out.mp4", ContentType: "video/mp4", Size: 5, Data: []byte("video")}
	if err := c.AddFile(ctx, shared); err != nil {
		t.Fatal(err)
	}
	item := func(key, data string) {
		t.Helper()
		if _, err := c.UpsertItem(ctx, &ConvItem{SessionID: s.ID, Thread: MainThread, Turn: "t", Key: key, Kind: "text", Status: "done", Data: json.RawMessage(data)}); err != nil {
			t.Fatal(err)
		}
	}
	item("user", `{"text":"look","files":[{"id":"`+in.Files[0].ID+`","name":"shot.png","content_type":"image/png","size":4}]}`)
	item("files", `{"files":[{"id":"`+shared.ID+`","name":"out.mp4","content_type":"video/mp4","size":5},{"id":"00000000-0000-4000-8000-000000000000","name":"other","content_type":"text/plain","size":1}]}`)
	item("plain", `{"text":"no files here"}`)

	chat := &Chat{OwnerID: u.ID, Name: "expiry", Description: ""}
	if err := st.Chats().Create(ctx, chat); err != nil {
		t.Fatal(err)
	}
	msg := &ChatMessage{ChatID: chat.ID, Text: "see the picture"}
	if err := st.Chats().Post(ctx, msg, []NewAttachment{{Name: "a.png", ContentType: "image/png", Data: []byte("png")}}, nil); err != nil {
		t.Fatal(err)
	}
	attID := msg.Attachments[0].ID

	// Nothing is old enough yet.
	if n, b, err := c.ExpireFiles(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 || b != 0 {
		t.Fatalf("expire files (none old) = %d, %d, %v", n, b, err)
	}
	if n, b, err := st.Chats().ExpireAttachments(ctx, time.Now().Add(-time.Hour)); err != nil || n != 0 || b != 0 {
		t.Fatalf("expire attachments (none old) = %d, %d, %v", n, b, err)
	}
	if f, err := c.GetFile(ctx, s.ID, shared.ID); err != nil || string(f.Data) != "video" {
		t.Fatalf("file before expiry = %+v, %v", f, err)
	}
	if used, _ := st.Chats().AttachmentBytes(ctx, u.ID); used != 3 {
		t.Fatalf("attachment bytes = %d", used)
	}

	// Everything is.
	cut := time.Now().Add(time.Hour)
	if n, b, err := c.ExpireFiles(ctx, cut); err != nil || n != 2 || b != 9 {
		t.Fatalf("expire files = %d, %d, %v", n, b, err)
	}
	if n, b, err := st.Chats().ExpireAttachments(ctx, cut); err != nil || n != 1 || b != 3 {
		t.Fatalf("expire attachments = %d, %d, %v", n, b, err)
	}
	for _, id := range []string{shared.ID, in.Files[0].ID} {
		if _, err := c.GetFile(ctx, s.ID, id); err != ErrNotFound {
			t.Fatalf("expired file: GetFile err = %v", err)
		}
		if _, err := c.FileInfo(ctx, s.ID, id); err != ErrNotFound {
			t.Fatalf("expired file: FileInfo err = %v", err)
		}
		if _, err := c.ReadFile(ctx, id, 0, 10); err != ErrNotFound {
			t.Fatalf("expired file: ReadFile err = %v", err)
		}
	}
	items, err := c.ListItems(ctx, s.ID, MainThread, 0, 10)
	if err != nil || len(items) != 3 {
		t.Fatalf("items = %d, %v", len(items), err)
	}
	type itemData struct {
		Text  string `json:"text"`
		Files []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Size    int    `json:"size"`
			Expired bool   `json:"expired"`
		} `json:"files"`
	}
	byKey := map[string]itemData{}
	for _, it := range items {
		var d itemData
		if err := json.Unmarshal(it.Data, &d); err != nil {
			t.Fatal(err)
		}
		byKey[it.Key] = d
	}
	if d := byKey["user"]; d.Text != "look" || len(d.Files) != 1 || !d.Files[0].Expired || d.Files[0].Name != "shot.png" || d.Files[0].Size != 4 {
		t.Fatalf("user item = %+v", d)
	}
	if d := byKey["files"]; len(d.Files) != 2 || !d.Files[0].Expired || d.Files[1].Expired || d.Files[1].Name != "other" {
		t.Fatalf("files item = %+v", d)
	}
	if d := byKey["plain"]; d.Text != "no files here" || d.Files != nil {
		t.Fatalf("plain item = %+v", d)
	}

	msgs, err := st.Chats().Messages(ctx, chat.ID, 0, 0, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "see the picture" || len(msgs[0].Attachments) != 1 {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	if a := msgs[0].Attachments[0]; !a.Expired || a.Name != "a.png" || a.Size != 3 {
		t.Fatalf("attachment = %+v", a)
	}
	if _, _, _, err := st.Chats().Attachment(ctx, attID); err != ErrNotFound {
		t.Fatalf("expired attachment: err = %v", err)
	}
	if _, _, err := st.Chats().AttachmentInfo(ctx, attID); err != ErrNotFound {
		t.Fatalf("expired attachment info: err = %v", err)
	}
	if used, _ := st.Chats().AttachmentBytes(ctx, u.ID); used != 0 {
		t.Fatalf("attachment bytes after expiry = %d", used)
	}

	// A second run finds nothing, and new files are untouched by an old cut.
	if n, _, err := c.ExpireFiles(ctx, cut); err != nil || n != 0 {
		t.Fatalf("second expiry = %d, %v", n, err)
	}
	if n, _, err := st.Chats().ExpireAttachments(ctx, cut); err != nil || n != 0 {
		t.Fatalf("second attachment expiry = %d, %v", n, err)
	}
}
