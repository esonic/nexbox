package codex

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/testutil"
)

func TestCodexImporter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	workDir := "/work/proj"
	id := "01a00000-0000-7000-8000-000000000001"
	path := filepath.Join(home, "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+id+".jsonl")

	testutil.WriteLines(t, path,
		`{"timestamp":"2026-01-01T00:00:00.000Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/work/proj","source":"cli"}}`,
		`{"timestamp":"2026-01-01T00:00:01.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-1"}}`,
		`{"timestamp":"2026-01-01T00:00:01.100Z","type":"turn_context","payload":{"model":"gpt-5.6-luna"}}`,
		`{"timestamp":"2026-01-01T00:00:01.200Z","type":"event_msg","payload":{"type":"user_message","message":"[Project: p | ID: 1 | Dir: /work/proj]\n\n[User Message]\nlist files"}}`,
		`{"timestamp":"2026-01-01T00:00:02.000Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"ls\"}","call_id":"c1"}}`,
		`{"timestamp":"2026-01-01T00:00:03.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"a.go"}}`,
		`{"timestamp":"2026-01-01T00:00:03.500Z","type":"response_item","payload":{"type":"function_call","name":"wait","arguments":"{}","call_id":"c2"}}`,
		`{"timestamp":"2026-01-01T00:00:03.600Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c2","output":"noise"}}`,
		`{"timestamp":"2026-01-01T00:00:04.000Z","type":"event_msg","payload":{"type":"patch_apply_end","call_id":"p1","success":true,"changes":{"/work/proj/a.go":{"type":"update","unified_diff":"@@ -1,1 +1,1 @@\n-old\n+new\n"}}}}`,
		`{"timestamp":"2026-01-01T00:00:05.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"all done"}]}}`,
		`{"timestamp":"2026-01-01T00:00:05.100Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":7}}}}`,
		`{"timestamp":"2026-01-01T00:00:06.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"turn-1"}}`,
		// Newer rollouts record the prompt only as a UserMessage item.
		`{"timestamp":"2026-01-01T00:01:00.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"turn-2"}}`,
		`{"timestamp":"2026-01-01T00:01:00.100Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"and again"}]}}}`,
		`{"timestamp":"2026-01-01T00:01:01.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"interrupted"}]}}`,
		`{"timestamp":"2026-01-01T00:01:02.000Z","type":"event_msg","payload":{"type":"turn_aborted"}}`,
	)
	// Sub-agent threads and other projects must not be listed.
	testutil.WriteLines(t, filepath.Join(home, "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-01a00000-0000-7000-8000-000000000002.jsonl"),
		`{"timestamp":"2026-01-01T00:00:00.000Z","type":"session_meta","payload":{"id":"01a00000-0000-7000-8000-000000000002","cwd":"/work/proj","source":{"subagent":{}}}}`,
		`{"timestamp":"2026-01-01T00:00:01.000Z","type":"event_msg","payload":{"type":"user_message","message":"child"}}`)

	imp := &sessionImporter{}
	list, _, err := imp.ListSessions(workDir, agent.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != id || list[0].Title != "list files" {
		t.Fatalf("unexpected listing: %+v", list)
	}

	got, err := imp.LoadSession(workDir, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "gpt-5.6-luna" || got.Title != "list files" {
		t.Fatalf("model/title = %q/%q", got.Model, got.Title)
	}
	if len(got.Messages) != 4 {
		t.Fatalf("got %d messages, want 4: %+v", len(got.Messages), got.Messages)
	}
	turn := got.Messages[1]
	var kinds []string
	for _, p := range turn.Parts {
		kinds = append(kinds, p.Type+":"+p.ToolName)
	}
	want := "tool_use:Bash,tool_result:,tool_use:FileChange,tool_result:,text:"
	if strings.Join(kinds, ",") != want {
		t.Fatalf("parts = %v, want %s", kinds, want)
	}
	if turn.Parts[0].Input != `{"command":"ls"}` {
		t.Fatalf("bash input = %v", turn.Parts[0].Input)
	}
	if !strings.Contains(turn.Parts[3].Diff, "+new") {
		t.Fatalf("file change diff = %q", turn.Parts[3].Diff)
	}
	if turn.Metadata.AgentCheckpoint != "turn-1" || turn.Metadata.InputTokens != 100 || turn.Metadata.CacheReadInputTokens != 60 || turn.Metadata.OutputTokens != 7 {
		t.Fatalf("metadata = %+v", turn.Metadata)
	}
	if got.Messages[2].Parts[0].Content != "and again" {
		t.Fatalf("UserMessage item prompt = %+v", got.Messages[2].Parts)
	}
	if got.Messages[3].Metadata.AgentCheckpoint != "" {
		t.Fatalf("aborted turn must not be forkable, got checkpoint %q", got.Messages[3].Metadata.AgentCheckpoint)
	}
}

func TestCodexListSessions_UserMessageItemPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	id := "01a00000-0000-7000-8000-000000000009"
	testutil.WriteLines(t, filepath.Join(home, "sessions", "2026", "01", "01", "rollout-2026-01-01T00-00-00-"+id+".jsonl"),
		`{"timestamp":"2026-01-01T00:00:00.000Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/work/proj","source":"vscode"}}`,
		`{"timestamp":"2026-01-01T00:00:01.000Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"[Project: p | ID: 1 | Dir: /work/proj]\n\n[User Message]\nitem-only prompt"}]}}}`)
	list, _, err := (&sessionImporter{}).ListSessions("/work/proj", agent.ListOptions{Limit: 5})
	if err != nil || len(list) != 1 || list[0].ID != id || list[0].Title != "item-only prompt" {
		t.Fatalf("list = %+v err=%v", list, err)
	}
}

func TestIsCodexActiveWriterError(t *testing.T) {
	busy := errors.New("thread/resume failed (-32600): thread 01a1 already has an active writer")
	if !isCodexActiveWriterError(busy) || isCodexSessionExpiredError(busy) {
		t.Fatal("active-writer failure must be detected and must not look like an expired session")
	}
	if isCodexActiveWriterError(nil) || isCodexActiveWriterError(errors.New("boom")) {
		t.Fatal("unrelated errors must not match")
	}
}
