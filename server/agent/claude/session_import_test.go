package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/testutil"
)

func TestClaudeImporter(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	workDir := "/work/my.proj"
	dir := filepath.Join(cfg, "projects", "-work-my-proj")
	id := "11111111-1111-1111-1111-111111111111"

	testutil.WriteLines(t, filepath.Join(dir, id+".jsonl"),
		`{"type":"user","uuid":"u1","cwd":"/work/my.proj","timestamp":"2026-01-01T00:00:00.000Z","message":{"role":"user","content":"[BeeHub Platform Context]\nctx\n[User Message]\nfix the bug"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:01.000Z","message":{"id":"m1","model":"claude-opus-4-8","role":"assistant","content":[{"type":"thinking","thinking":"hmm"}],"usage":{"input_tokens":5,"output_tokens":1}}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T00:00:02.000Z","message":{"id":"m1","model":"claude-opus-4-8","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":5,"output_tokens":9}}}`,
		`{"type":"assistant","uuid":"s1","isSidechain":true,"timestamp":"2026-01-01T00:00:02.500Z","message":{"id":"mx","role":"assistant","content":[{"type":"text","text":"subagent noise"}]}}`,
		`{"type":"user","uuid":"r1","timestamp":"2026-01-01T00:00:03.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"a.go","is_error":false}]}}`,
		`{"type":"assistant","uuid":"a3","timestamp":"2026-01-01T00:00:04.000Z","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":7,"output_tokens":2}}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:10.000Z","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
		`{"type":"user","uuid":"u3","timestamp":"2026-01-01T00:00:11.000Z","message":{"role":"user","content":"thanks"}}`,
		`{"type":"ai-title","aiTitle":"Bug fix chat"}`,
	)
	// Helper-call transcript and a cwd-collision transcript must not be listed.
	testutil.WriteLines(t, filepath.Join(dir, "22222222-2222-2222-2222-222222222222.jsonl"),
		`{"type":"user","uuid":"x","cwd":"/work/my.proj","message":{"role":"user","content":"[User Message]\nSummarize the following"}}`)
	testutil.WriteLines(t, filepath.Join(dir, "33333333-3333-3333-3333-333333333333.jsonl"),
		`{"type":"user","uuid":"y","cwd":"/work/my/proj","message":{"role":"user","content":"other project"}}`)

	imp := &sessionImporter{}
	list, _, err := imp.ListSessions(workDir, agent.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != id || list[0].Title != "fix the bug" {
		t.Fatalf("unexpected listing: %+v", list)
	}

	got, err := imp.LoadSession(workDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Bug fix chat" || got.Model != "opus" {
		t.Fatalf("title/model = %q/%q", got.Title, got.Model)
	}
	// user, assistant (whole turn), user
	if len(got.Messages) != 3 {
		t.Fatalf("got %d messages, want 3: %+v", len(got.Messages), got.Messages)
	}
	if got.Messages[0].Parts[0].Content != "fix the bug" || got.Messages[2].Parts[0].Content != "thanks" {
		t.Fatalf("user prompts not stripped/filtered: %+v / %+v", got.Messages[0].Parts, got.Messages[2].Parts)
	}
	turn := got.Messages[1]
	var kinds []string
	for _, p := range turn.Parts {
		kinds = append(kinds, p.Type)
	}
	if strings.Join(kinds, ",") != "thinking,tool_use,tool_result,text" {
		t.Fatalf("assistant parts = %v", kinds)
	}
	if turn.Parts[1].ToolName != "Bash" || turn.Parts[1].Input != `{"command":"ls"}` || turn.Parts[1].State != "complete" {
		t.Fatalf("tool_use = %+v", turn.Parts[1])
	}
	if turn.Metadata.AgentCheckpoint != "a3" || turn.Metadata.SessionID != id || turn.Metadata.ToolCalls != 1 {
		t.Fatalf("metadata = %+v", turn.Metadata)
	}
	// m1 usage is the last repeat (5/9), plus m2 (7/2)
	if turn.Metadata.InputTokens != 12 || turn.Metadata.OutputTokens != 11 {
		t.Fatalf("tokens = %d/%d", turn.Metadata.InputTokens, turn.Metadata.OutputTokens)
	}

	if _, err := imp.LoadSession(workDir, "../etc/passwd"); err != agent.ErrImportNotFound {
		t.Fatalf("path traversal id: %v", err)
	}
}

func TestListSessionsPaging(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	dir := filepath.Join(cfg, "projects", "-work-p")
	ids := []string{"s1", "s2", "s3", "s4", "s5"}
	for i, id := range ids {
		path := filepath.Join(dir, id+".jsonl")
		testutil.WriteLines(t, path, `{"type":"user","uuid":"`+id+`","cwd":"/work/p","message":{"role":"user","content":"prompt `+id+`"}}`)
		mod := time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	imp := &sessionImporter{}
	skip := func(id string) bool { return id == "s4" } // already in BeeHub

	var got []string
	opts := agent.ListOptions{Limit: 2, Skip: skip}
	for pages := 0; pages < 5; pages++ {
		page, more, err := imp.ListSessions("/work/p", opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range page {
			got = append(got, s.ID)
		}
		if !more {
			break
		}
		opts.Before = page[len(page)-1].UpdatedAt
	}
	if strings.Join(got, ",") != "s5,s3,s2,s1" {
		t.Fatalf("paged ids = %v", got)
	}
}
