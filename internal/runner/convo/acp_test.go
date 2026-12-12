package convo

import (
	"encoding/json"
	"testing"
)

func TestACPReadModels(t *testing.T) {
	// OpenCode 1.19: models as a session config option.
	a := &ACP{}
	cur := a.readModels(json.RawMessage(`{"sessionId":"s","configOptions":[{"id":"mode","category":"mode","type":"select","currentValue":"build","options":[{"value":"build","name":"Build"}]},
		{"id":"model","name":"Model","category":"model","type":"select","currentValue":"local/test","options":[{"value":"local/test","name":"Local/Test"},{"name":"Group","options":[{"value":"local/other","name":"Local/Other"}]}]}]}`))
	if cur != "local/test" || a.modelOption != "model" || len(a.models) != 2 || a.models[1].ID != "local/other" {
		t.Fatalf("config option: cur=%q option=%q models=%+v", cur, a.modelOption, a.models)
	}
	// The older models field.
	b := &ACP{}
	cur = b.readModels(json.RawMessage(`{"sessionId":"s","models":{"currentModelId":"m1","availableModels":[{"modelId":"m1","name":"One"},{"modelId":"m2","name":"Two"}]}}`))
	if cur != "m1" || b.modelOption != "" || len(b.models) != 2 {
		t.Fatalf("models field: cur=%q option=%q models=%+v", cur, b.modelOption, b.models)
	}
}

func TestACPFinishesBlocksMidTurn(t *testing.T) {
	// A long turn interleaves thinking, answer text and tool calls. Each block
	// must be marked done when the next one supersedes it, not only at turn end,
	// or the UI keeps the spinner/cursor on finished blocks (see closeStreamed).
	a := &ACP{turn: "t1", events: make(chan Event, 64),
		streamed: map[string]string{}, tools: map[string]*Tool{}}
	upd := func(su, text string) {
		a.update(json.RawMessage(`{"update":{"sessionUpdate":"` + su +
			`","content":{"type":"text","text":"` + text + `"}}}`))
	}
	upd("agent_thought_chunk", "think a")                                                                                     // opens thinking #1
	upd("agent_message_chunk", "ans a")                                                                                       // opens text #1, must close thinking #1
	upd("agent_thought_chunk", "think b")                                                                                     // opens thinking #2, must close text #1
	a.update(json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"tc1","kind":"bash","status":"pending"}}`)) // must close thinking #2
	close(a.events)

	var doneKinds []string
	seenRunning := map[string]bool{}
	for ev := range a.events {
		it := ev.Item
		if it == nil || (it.Kind != KindThinking && it.Kind != KindText) {
			continue
		}
		switch it.Status {
		case StatusRunning:
			seenRunning[it.Key] = true
		case StatusDone:
			doneKinds = append(doneKinds, string(it.Kind))
			if !seenRunning[it.Key] {
				t.Fatalf("done for a block never streamed: %s", it.Key)
			}
		}
	}
	// thinking #1, text #1, thinking #2 each closed as the next block arrived.
	want := []string{string(KindThinking), string(KindText), string(KindThinking)}
	if len(doneKinds) != len(want) {
		t.Fatalf("mid-turn done events = %v, want %v", doneKinds, want)
	}
	for i := range want {
		if doneKinds[i] != want[i] {
			t.Fatalf("done[%d]=%s, want %s (all: %v)", i, doneKinds[i], want[i], doneKinds)
		}
	}
	if len(a.streamed) != 0 {
		t.Fatalf("streamed not emptied after blocks closed: %v", a.streamed)
	}
}
