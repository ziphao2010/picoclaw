package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSession(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write session: %v", err)
	}
	return path
}

func TestResumePromptPending(t *testing.T) {
	prompt := `{"role":"user","content":"` + resumePrompt + `","created_at":"2026-12-13T01:00:00+08:00"}`

	if !resumePromptPending(writeSession(t,
		`{"role":"user","content":"hi","created_at":"2026-12-13T00:59:00+08:00"}`, prompt)) {
		t.Fatal("an unanswered resume prompt should be reported as pending")
	}
	if resumePromptPending(writeSession(t, prompt, `{"role":"assistant","content":"HEARTBEAT_OK"}`)) {
		t.Fatal("an answered resume prompt is not pending")
	}
	if resumePromptPending(writeSession(t, `{"role":"user","content":"继续刚才的事"}`)) {
		t.Fatal("an ordinary user message is not a resume prompt")
	}
}

func TestResumePromptPendingEdgeCases(t *testing.T) {
	if resumePromptPending(filepath.Join(t.TempDir(), "missing.jsonl")) {
		t.Fatal("a missing history file must not block the resume")
	}
	if resumePromptPending(writeSession(t)) {
		t.Fatal("an empty history is not pending")
	}
	if resumePromptPending(writeSession(t, `{"role":"assistant","content":"ok"}`, "not json")) {
		t.Fatal("an unparsable last line must not be treated as a pending prompt")
	}

	// The last line is still found when the history is larger than the tail window.
	filler := `{"role":"assistant","content":"` + strings.Repeat("x", 600) + `"}`
	lines := make([]string, 0, 40)
	for i := 0; i < 30; i++ {
		lines = append(lines, filler)
	}
	lines = append(lines, `{"role":"user","content":"`+resumePrompt+`"}`)
	if !resumePromptPending(writeSession(t, lines...)) {
		t.Fatal("a pending prompt must be found in a history larger than the tail window")
	}
}
