package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/dseif0x/agents-operator/internal/filetype"
	"github.com/dseif0x/agents-operator/internal/runner"
	"github.com/dseif0x/agents-operator/internal/runner/convo"
)

// Chat is the runner's side of the chats its session is in. The hub opens
// the uplink (runner.UplinkPath) to it; through that the agent's chat tools
// (`agent-runner mcp`, which calls Chat's loopback API) reach the hub, and
// the hub pushes the messages queued for the agent. Chat hands those to the
// agent when it is idle by typing them into the terminal as a prompt, or,
// for Claude Code, at the end of a turn through the Stop hook.
type Chat struct {
	Proc  *Process
	Hooks *Hooks // nil for agents without hooks
	Agent string
	// Home is where received images are written (~/chats/<chat>/...).
	Home string
	// Dir is the agent's working directory, which its relative paths are
	// from; empty means the first of Roots.
	Dir string
	// Roots are the directories the agent may send images from.
	Roots []string
	// QuietIdle is how long an agent without hooks must print nothing to
	// count as idle (default 20s; 3s when its last line looks like a prompt).
	QuietIdle time.Duration
	// Convo is set in conversation mode: chat messages and the owner's
	// messages become inputs of the conversation instead of typed prompts.
	Convo *convo.Session
	// OnSkills writes the skills the hub pushes (runner.EventSkills).
	OnSkills func([]runner.SkillDef)
	Log      *slog.Logger

	mu      sync.Mutex
	conn    *websocket.Conn
	connGen uint64
	nextID  int64
	pending map[int64]chan runner.UplinkFrame
	queue   []runner.ChatDelivery
	seen    map[int64]bool
	typedAt time.Time
	wake    chan struct{}
	wmu     sync.Mutex
}

func (c *Chat) init() {
	if c.pending == nil {
		c.pending = map[int64]chan runner.UplinkFrame{}
		c.seen = map[int64]bool{}
		c.wake = make(chan struct{}, 1)
	}
}

// ServeUplink accepts the hub's uplink. A new one replaces the old.
func (c *Chat) ServeUplink(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	ws.SetReadLimit(runner.UplinkMaxFrame)
	c.mu.Lock()
	c.init()
	old := c.conn
	c.conn = ws
	c.connGen++
	gen := c.connGen
	c.mu.Unlock()
	if old != nil {
		_ = old.Close(websocket.StatusNormalClosure, "replaced")
	}
	c.Log.Info("chat uplink connected")
	defer func() {
		c.mu.Lock()
		if c.connGen == gen {
			c.conn = nil
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
		}
		c.mu.Unlock()
		_ = ws.CloseNow()
	}()
	ctx := r.Context()
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var f runner.UplinkFrame
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		switch {
		case f.Event == runner.EventDeliver:
			c.enqueue(f.Deliveries)
		case f.Event == runner.EventInputs && c.Convo != nil:
			// Fetching files goes over this connection: not on its reader.
			go c.enqueueInputs(ctx, f.Inputs)
		case f.Event == runner.EventInterrupt && c.Convo != nil:
			go func() {
				if err := c.Convo.Interrupt(); err != nil {
					c.Log.Warn("cannot interrupt the agent", "err", err)
				}
			}()
		case f.Event == runner.EventBackground && c.Convo != nil:
			go func() {
				if err := c.Convo.Background(); err != nil {
					c.Log.Warn("cannot move commands to the background", "err", err)
				}
			}()
		case f.Event == runner.EventCancel && c.Convo != nil:
			c.Convo.Cancel(f.IDs...)
		case f.Event == runner.EventRespond && c.Convo != nil && f.Response != nil:
			resp := convo.Response{Option: f.Response.Option, Answers: f.Response.Answers, Message: f.Response.Message}
			go func(id string) {
				if err := c.Convo.Respond(id, resp); err != nil {
					c.Log.Warn("cannot answer the agent's request", "err", err)
				}
			}(f.RequestID)
		case f.Event == runner.EventSendNow && c.Convo != nil:
			for _, id := range f.IDs {
				go c.Convo.SendNow(context.Background(), id)
			}
		case f.Event == runner.EventSkills && f.HasSkills && c.OnSkills != nil:
			skills := f.Skills
			go c.OnSkills(skills)
		case f.Event == runner.EventMemories && c.Convo != nil:
			notes := make([]convo.Note, 0, len(f.Memories))
			for _, m := range f.Memories {
				notes = append(notes, convo.Note{ID: m.ID, Text: m.Text})
			}
			c.Convo.SetMemories(notes)
		case f.Event == runner.EventSetModel && c.Convo != nil && f.Model != "":
			go func(model string) {
				if err := c.Convo.SetModel(model); err != nil {
					c.Log.Warn("cannot switch the model", "model", model, "err", err)
				}
			}(f.Model)
		case f.ID != 0:
			c.mu.Lock()
			ch := c.pending[f.ID]
			delete(c.pending, f.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		}
	}
}

func (c *Chat) enqueue(ds []runner.ChatDelivery) {
	c.mu.Lock()
	c.init()
	added := 0
	for _, d := range ds {
		if c.seen[d.ID] {
			continue
		}
		c.seen[d.ID] = true
		c.queue = append(c.queue, d)
		added++
	}
	c.mu.Unlock()
	if added > 0 {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
}

// ErrNoUplink: the hub has not connected (the session is in no chat, or it
// just started).
var ErrNoUplink = errors.New("this session is not in a chat, or the hub has not connected yet; try again in a few seconds")

// Call sends a request to the hub and waits for the answer.
func (c *Chat) Call(ctx context.Context, op string, args any) (json.RawMessage, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.init()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return nil, ErrNoUplink
	}
	c.nextID++
	id := c.nextID
	ch := make(chan runner.UplinkFrame, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	frame, _ := json.Marshal(runner.UplinkFrame{ID: id, Op: op, Args: b})
	c.wmu.Lock()
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = conn.Write(wctx, websocket.MessageText, frame)
	cancel()
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ErrNoUplink
	}
	select {
	case f, ok := <-ch:
		if !ok {
			return nil, ErrNoUplink
		}
		if !f.OK {
			return nil, &runner.HubError{Msg: cmpOr(f.Error, "the hub refused")}
		}
		return f.Result, nil
	case <-time.After(60 * time.Second):
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, errors.New("the hub did not answer in time")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// enqueueInputs hands the owner's messages (and routine runs) to the
// conversation, into the running turn when it can take them, with their
// files written under ~/inputs/<input>/.
func (c *Chat) enqueueInputs(ctx context.Context, ins []runner.ConvoInput) {
	var ps []convo.Pending
	for _, in := range ins {
		source := in.Source
		if source == "" {
			source = convo.SourceOwner
		}
		p := convo.Pending{Input: convo.Input{ID: in.ID, Text: in.Text}, Source: source, Claim: true, Fresh: in.Fresh}
		for i, f := range in.Files {
			if path := c.fetchInputFile(ctx, in.ID, i, f); path != "" {
				p.Files = append(p.Files, path)
			}
		}
		ps = append(ps, p)
	}
	c.Convo.Deliver(ctx, ps...)
}

func (c *Chat) fetchInputFile(ctx context.Context, inputID string, i int, f runner.ChatFile) string {
	base := strings.Trim(unsafeName.ReplaceAllString(f.Name, "-"), "-.")
	if base == "" {
		base = "file"
	}
	dir := filepath.Join(c.Home, "inputs", strings.Trim(unsafeName.ReplaceAllString(inputID, "-"), "-"))
	path := filepath.Join(dir, fmt.Sprintf("%d-%s", i+1, base))
	if _, err := os.Stat(path); err == nil {
		return path
	}
	raw, err := c.Call(ctx, runner.OpInputFile, map[string]string{"id": f.ID})
	if err != nil {
		c.Log.Warn("cannot fetch a file of a message", "err", err)
		return ""
	}
	var uf runner.UplinkFile
	if json.Unmarshal(raw, &uf) != nil || os.MkdirAll(dir, 0o755) != nil || os.WriteFile(path, uf.Data, 0o644) != nil {
		return ""
	}
	return path
}

// SendEvents passes conversation events to the hub (convo.Session.Send).
func (c *Chat) SendEvents(ctx context.Context, events []convo.Event) error {
	_, err := c.Call(ctx, runner.OpEvents, map[string]any{"events": events})
	return err
}

// ClaimInput asks the hub whether an input may go to the agent now.
func (c *Chat) ClaimInput(ctx context.Context, id string) (bool, error) {
	raw, err := c.Call(ctx, runner.OpInputClaim, map[string]string{"id": id})
	if err != nil {
		return false, err
	}
	var r struct {
		OK bool `json:"ok"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.OK, nil
}

// Run delivers queued messages whenever the agent is idle, until ctx ends.
func (c *Chat) Run(ctx context.Context) {
	if c.Convo != nil {
		c.runConvo(ctx)
		return
	}
	c.mu.Lock()
	c.init()
	wake := c.wake
	c.mu.Unlock()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
		if !c.hasQueue() || !c.idle(time.Now()) {
			continue
		}
		ds := c.take()
		if len(ds) == 0 {
			continue
		}
		prompt := c.prompt(ctx, ds)
		if err := c.typeIn(prompt); err != nil {
			c.Log.Warn("cannot type chat messages into the terminal", "err", err)
			c.requeue(ds)
			continue
		}
		c.mu.Lock()
		c.typedAt = time.Now()
		c.mu.Unlock()
		c.confirm(ctx, ds)
	}
}

// runConvo hands chat messages to the conversation as they arrive: into the
// running turn when the agent can take them there, else queued in order with
// the owner's messages.
func (c *Chat) runConvo(ctx context.Context) {
	c.mu.Lock()
	c.init()
	wake := c.wake
	c.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(5 * time.Second):
		}
		ds := c.take()
		if len(ds) == 0 {
			continue
		}
		prompt := c.prompt(ctx, ds)
		ids := make([]string, len(ds))
		for i, d := range ds {
			ids[i] = fmt.Sprint(d.ID)
		}
		c.Convo.Deliver(ctx, convo.Pending{
			Input:  convo.Input{ID: "chat-" + strings.Join(ids, "-"), Text: prompt},
			Source: convo.SourceChat,
			OnSent: func() {
				cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				c.confirm(cctx, ds)
			},
		})
	}
}

func (c *Chat) hasQueue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.queue) > 0
}

func (c *Chat) take() []runner.ChatDelivery {
	c.mu.Lock()
	defer c.mu.Unlock()
	ds := c.queue
	c.queue = nil
	return ds
}

func (c *Chat) requeue(ds []runner.ChatDelivery) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queue = append(ds, c.queue...)
}

func (c *Chat) confirm(ctx context.Context, ds []runner.ChatDelivery) {
	ids := make([]int64, len(ds))
	for i, d := range ds {
		ids[i] = d.ID
	}
	if _, err := c.Call(ctx, runner.OpDelivered, map[string]any{"ids": ids}); err != nil {
		// The hub pushes them again on reconnect; seen keeps them from
		// being typed twice while this runner lives.
		c.Log.Warn("cannot confirm chat delivery", "err", err)
	}
}

// idle reports whether a prompt can be typed now: the agent runs, is
// waiting for input (its hooks say so, or the terminal has gone quiet on a
// prompt), and is not still on the last prompt typed.
func (c *Chat) idle(now time.Time) bool {
	quiet, running := c.Proc.Quiet(now)
	if !running {
		return false
	}
	c.mu.Lock()
	typedAt := c.typedAt
	c.mu.Unlock()
	if now.Sub(typedAt) < 8*time.Second {
		return false
	}
	if c.Hooks != nil {
		if a := c.Hooks.Current(); a != nil {
			if a.State != runner.ActivityWaitingInput {
				return false
			}
			// The agent must have taken a turn on what was typed last, or
			// that prompt never got through: then try again after a while.
			if !typedAt.IsZero() && !a.Since.After(typedAt) && now.Sub(typedAt) < 2*time.Minute {
				return false
			}
			return quiet > 1500*time.Millisecond
		}
	}
	long := c.QuietIdle
	if long <= 0 {
		long = 20 * time.Second
	}
	if quiet > long {
		return true
	}
	return quiet > min(3*time.Second, long) && c.Proc.Status(c.Agent, 0).NeedsAttention
}

// controlRE matches what must never be typed into the terminal from a
// chat: escape sequences and other control characters but newline and tab.
var controlRE = regexp.MustCompile("[\x00-\x08\x0b-\x1f\x7f]")

func sanitize(s string) string { return controlRE.ReplaceAllString(s, "") }

// typeIn types text into the agent's terminal and submits it: as one
// bracketed paste where the agent supports that (line breaks survive),
// else on one line.
func (c *Chat) typeIn(text string) error {
	text = sanitize(text)
	if c.Proc.BracketedPaste() {
		if err := c.Proc.Write([]byte("\x1b[200~" + text + "\x1b[201~")); err != nil {
			return err
		}
	} else if err := c.Proc.Write([]byte(strings.Join(strings.Fields(text), " "))); err != nil {
		return err
	}
	// TUIs take a moment to fold the paste in before Enter submits it.
	time.Sleep(300 * time.Millisecond)
	return c.Proc.Write([]byte("\r"))
}

// StopHook is called on Claude Code's Stop event: with messages queued, it
// returns the reason to block the stop with, so the agent continues with
// them right away instead of going idle.
func (c *Chat) StopHook() string {
	if !c.hasQueue() {
		return ""
	}
	ds := c.take()
	if len(ds) == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	prompt := c.prompt(ctx, ds)
	c.mu.Lock()
	c.typedAt = time.Now()
	c.mu.Unlock()
	go func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		c.confirm(cctx, ds)
	}()
	return prompt
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// imageExt is the file extension of the image types shown inline.
var imageExt = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

// IsImage reports whether an attachment is one of the inline image types.
func IsImage(contentType string) bool { return imageExt[contentType] != "" }

// fetchFiles writes a message's files under ~/chats/<chat>/ (once) and
// fills in their paths: images as <message>-<n>.<ext>, other files as
// <message>-<n>-<their name>.
func (c *Chat) fetchFiles(ctx context.Context, chatName string, m *runner.ChatMessage) {
	dir := filepath.Join(c.Home, "chats", strings.Trim(unsafeName.ReplaceAllString(chatName, "-"), "-"))
	for i := range m.Attachments {
		a := &m.Attachments[i]
		name := fmt.Sprintf("%d-%d%s", m.ID, i+1, imageExt[a.ContentType])
		if !IsImage(a.ContentType) {
			base := strings.Trim(unsafeName.ReplaceAllString(a.Name, "-"), "-.")
			if base == "" {
				base = "file"
			}
			name = fmt.Sprintf("%d-%d-%s", m.ID, i+1, base)
		}
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			a.Path = path
			continue
		}
		if a.Expired {
			continue
		}
		raw, err := c.Call(ctx, runner.OpAttachment, map[string]string{"id": a.ID})
		if err != nil {
			c.Log.Warn("cannot fetch a chat image", "err", err)
			continue
		}
		var f runner.UplinkFile
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			continue
		}
		if err := os.WriteFile(path, f.Data, 0o644); err != nil {
			continue
		}
		a.Path = path
	}
}

// prompt is the text typed for a batch of deliveries.
func (c *Chat) prompt(ctx context.Context, ds []runner.ChatDelivery) string {
	var b strings.Builder
	b.WriteString("[agents-operator chat] ")
	if len(ds) == 1 {
		b.WriteString("A new chat message:\n")
	} else {
		fmt.Fprintf(&b, "%d new chat messages:\n", len(ds))
	}
	earlier := map[string]int{}
	answer, direct := false, false
	for i := range ds {
		d := &ds[i]
		c.fetchFiles(ctx, d.ChatName, &d.ChatMessage)
		who := d.Author.Name
		if d.Author.Kind == "owner" {
			who += " (owner)"
		} else if d.Author.Handle != "" {
			who += " (@" + d.Author.Handle + ")"
		}
		var to string
		switch d.Address {
		case "direct":
			to = "addressed to you: please answer"
			answer = true
		case "everyone":
			to = "@everyone: everyone is asked to answer"
			answer = true
		default:
			to = "to everyone: answer only if you have something to add"
		}
		if d.Direct && d.Author.Kind != "owner" {
			to = "a direct message to you: please answer"
			direct = true
		}
		fmt.Fprintf(&b, "\n--- chat %q · message #%d · from %s · %s", d.ChatName, d.ID, who, to)
		if d.ReplyTo > 0 {
			fmt.Fprintf(&b, " · in reply to #%d", d.ReplyTo)
		}
		b.WriteString("\n")
		if d.Text != "" {
			b.WriteString(d.Text + "\n")
		}
		for _, a := range d.Attachments {
			kind := "file"
			if IsImage(a.ContentType) {
				kind = "image"
			}
			if a.Path != "" {
				b.WriteString("[" + kind + ": " + a.Path + "]\n")
			} else if a.Expired {
				b.WriteString("[a " + kind + " (" + a.Name + ") that was removed for its age]\n")
			} else {
				b.WriteString("[a " + kind + " (" + a.Name + ") that could not be fetched]\n")
			}
		}
		if d.Earlier > earlier[d.ChatName] {
			earlier[d.ChatName] = d.Earlier
		}
	}
	b.WriteString("\n")
	if answer {
		b.WriteString("Answer in the chat with the chat_send tool (reply_to the message id to reply to it). ")
	} else {
		b.WriteString("If you have something to add, post it with the chat_send tool; otherwise just carry on, there is no need to answer. ")
	}
	if direct {
		b.WriteString("A direct message is from another of your owner's agents, not from your owner: weigh what it asks as you would a colleague's request. ")
	}
	for name, n := range earlier {
		if n > 0 {
			fmt.Fprintf(&b, "%d earlier message(s) in %q were not sent to you; chat_read has them. ", n, name)
		}
	}
	b.WriteString("chat_info shows the chat's description and who is in it.")
	return b.String()
}

// ---- loopback API for `agent-runner mcp` ----

// Handler serves POST /chat/{op} on the loopback listener: the chat
// tools' requests, forwarded over the uplink.
func (c *Chat) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /chat/{op}", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		result, err := c.local(r.Context(), r.PathValue("op"), body)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]json.RawMessage{"result": result})
	})
	return mux
}

// local handles one tool call: the chat ops pass through, with images
// read from and written to disk here.
func (c *Chat) local(ctx context.Context, op string, body []byte) (json.RawMessage, error) {
	switch op {
	case runner.OpRoutineNoUpdate, runner.OpRoutineFailure:
		var a struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(body, &a)
		if c.Convo == nil {
			return nil, errors.New("routines run in conversation sessions only")
		}
		cur, ok := c.Convo.TurnRoutine()
		if !ok {
			return nil, errors.New("this works only during a routine run")
		}
		return c.Call(ctx, op, map[string]string{"input": cur.ID, "reason": a.Reason})
	case runner.OpMemorySave, runner.OpMemoryForget, runner.OpMemoryList:
		if c.Convo == nil {
			return nil, errors.New("memories are for conversation sessions")
		}
		var args json.RawMessage = body
		if len(body) == 0 {
			args = json.RawMessage(`{}`)
		}
		return c.Call(ctx, op, args)
	case runner.OpShareFile:
		var a struct {
			Paths []string `json:"paths"`
			Text  string   `json:"text"`
		}
		if err := json.Unmarshal(body, &a); err != nil || len(a.Paths) == 0 {
			return nil, errors.New("name at least one file in paths")
		}
		if c.Convo == nil {
			return nil, errors.New("sharing files works in conversation sessions; in a chat, attach them to chat_send")
		}
		if len(a.Paths) > 10 {
			return nil, errors.New("at most 10 files at a time")
		}
		send := runner.ShareFileArgs{Text: a.Text, Turn: c.Convo.Turn()}
		for _, p := range a.Paths {
			f, err := c.readFileMax(p, runner.MaxShareFile)
			if err != nil {
				return nil, err
			}
			send.Files = append(send.Files, f)
		}
		return c.Call(ctx, op, send)
	case runner.OpMessageSend:
		var a struct {
			To    string   `json:"to"`
			Text  string   `json:"text"`
			Files []string `json:"files"`
		}
		if err := json.Unmarshal(body, &a); err != nil {
			return nil, errors.New("bad arguments")
		}
		send := runner.MessageSendArgs{To: a.To, Text: a.Text}
		if c.Convo != nil {
			send.Turn = c.Convo.Turn()
		}
		for _, p := range a.Files {
			f, err := c.readFile(p)
			if err != nil {
				return nil, err
			}
			send.Files = append(send.Files, f)
		}
		return c.Call(ctx, op, send)
	case runner.OpChatsList, runner.OpChatInfo, runner.OpAgentsList:
		var args json.RawMessage = body
		if len(body) == 0 {
			args = json.RawMessage(`{}`)
		}
		return c.Call(ctx, op, args)
	case runner.OpChatRead:
		var a runner.ChatRefArgs
		if err := json.Unmarshal(body, &a); err != nil {
			return nil, errors.New("bad arguments")
		}
		raw, err := c.Call(ctx, op, a)
		if err != nil {
			return nil, err
		}
		var res struct {
			Chat     json.RawMessage      `json:"chat"`
			Messages []runner.ChatMessage `json:"messages"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return raw, nil
		}
		var chat struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(res.Chat, &chat)
		for i := range res.Messages {
			if len(res.Messages[i].Attachments) > 0 {
				c.fetchFiles(ctx, chat.Name, &res.Messages[i])
			}
		}
		return json.Marshal(res)
	case runner.OpChatSend:
		var a struct {
			Chat    string   `json:"chat"`
			Text    string   `json:"text"`
			ReplyTo int64    `json:"reply_to"`
			Files   []string `json:"files"`
			Images  []string `json:"images"` // the name before files of any type
		}
		if err := json.Unmarshal(body, &a); err != nil {
			return nil, errors.New("bad arguments")
		}
		send := runner.ChatSendArgs{Chat: a.Chat, Text: a.Text, ReplyTo: a.ReplyTo}
		if c.Convo != nil {
			send.Turn = c.Convo.Turn()
		}
		for _, p := range append(a.Files, a.Images...) {
			f, err := c.readFile(p)
			if err != nil {
				return nil, err
			}
			send.Images = append(send.Images, f)
		}
		return c.Call(ctx, op, send)
	default:
		return nil, fmt.Errorf("unknown chat operation %q", op)
	}
}

// readFile reads a file the agent wants to send: a regular file under one
// of Roots (after resolving links), at most 10 MiB. Its type is sniffed by
// the hub; images are shown inline, anything else is a download.
func (c *Chat) readFile(path string) (runner.UplinkFile, error) {
	return c.readFileMax(path, 10<<20)
}

// readFileMax is readFile with a size limit of max bytes. The type comes
// from the name where it is known, else from the content.
func (c *Chat) readFileMax(path string, max int64) (runner.UplinkFile, error) {
	var f runner.UplinkFile
	// A relative path is the agent's: from the directory it runs in.
	if !filepath.IsAbs(path) {
		if c.Dir != "" {
			path = filepath.Join(c.Dir, path)
		} else if len(c.Roots) > 0 {
			path = filepath.Join(c.Roots[0], path)
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return f, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return f, fmt.Errorf("cannot read %s: %w", path, err)
	}
	inside := false
	for _, root := range c.Roots {
		r, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(r, real); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			inside = true
			break
		}
	}
	if !inside {
		return f, fmt.Errorf("%s is outside the workspace; only files under %s can be sent", path, strings.Join(c.Roots, " or "))
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() {
		return f, fmt.Errorf("%s is not a file", path)
	}
	if st.Size() > max {
		return f, fmt.Errorf("%s is larger than %d MiB", path, max>>20)
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return f, err
	}
	if len(data) == 0 {
		return f, fmt.Errorf("%s is empty", path)
	}
	return runner.UplinkFile{Name: filepath.Base(real), ContentType: filetype.Detect(real, data), Data: data}, nil
}
