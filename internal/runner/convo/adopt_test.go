package convo

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Claude Code names a project directory after the working directory with
// every character that is not a letter or a digit as "-", so a repository
// directory with a dot or an underscore is not found by replacing slashes.
func TestClaudeProjectDir(t *testing.T) {
	home := t.TempDir()
	for dir, want := range map[string]string{
		"/workspace":             "-workspace",
		"/workspace/app":         "-workspace-app",
		"/workspace/my.app":      "-workspace-my-app",
		"/workspace/my_app-2":    "-workspace-my-app-2",
		"/workspace/.dotfiles":   "-workspace--dotfiles",
		"/workspace/Agents_v1.2": "-workspace-Agents-v1-2",
	} {
		if got := claudeProjectDir(home, dir); got != filepath.Join(home, ".claude", "projects", want) {
			t.Errorf("project directory of %s = %s, want %s", dir, filepath.Base(got), want)
		}
	}
}

// A terminal session that ran in a repository is continued from there.
func TestAdoptClaudeInRepository(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, ".claude", "projects", "-workspace-my-app")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string, age time.Duration) {
		t.Helper()
		path := filepath.Join(project, name)
		if err := os.WriteFile(path, []byte(`{"type":"user","uuid":"u1","message":{"content":"`+text+`"}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("old.jsonl", "earlier", time.Hour)
	write("new.jsonl", "fix the build", time.Minute)
	write("agent-sub.jsonl", "a sub-agent", 0)

	ref, items := AdoptClaude(home, "/workspace/my.app")
	if ref != "new" || len(items) != 1 || items[0].Item == nil || items[0].Item.Text != "fix the build" {
		t.Fatalf("adopted %q with %+v", ref, items)
	}
	// The workspace above has its own conversations, here none.
	if ref, _ := AdoptClaude(home, "/workspace"); ref != "" {
		t.Fatalf("adopted %q from another directory", ref)
	}
}
