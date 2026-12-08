package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/esonic/nexbox/agent"
)

func TestClaudeAgent_New(t *testing.T) {
	a := NewClaudeAgent()
	if a == nil {
		t.Fatal("expected non-nil ClaudeAgent")
	}
	if a.CLIPath != "claude" {
		t.Errorf("CLIPath = %q, want %q", a.CLIPath, "claude")
	}
}

func TestClaudeAgent_ImplementsAgent(t *testing.T) {
	var _ agent.Agent = (*ClaudeAgent)(nil)
}

func TestClaudeAgent_SendMessage_InvalidWorkDir(t *testing.T) {
	a := NewClaudeAgent()
	ctx := context.Background()

	_, err := a.SendMessage(ctx, agent.Request{
		ConversationID: "conv-1",
		SessionID:      "sess-1",
		WorkDir:        "/nonexistent/dir/that/does/not/exist",
		Message:        "hello",
	}, func(agent.StreamEvent) {})
	if err == nil {
		t.Fatal("expected error for non-existent work dir")
	}
	if !strings.Contains(err.Error(), "work directory does not exist") {
		t.Errorf("error = %q, want to contain 'work directory does not exist'", err.Error())
	}
}

func TestClaudeAgent_SendMessage_WorkDirIsFile(t *testing.T) {
	a := NewClaudeAgent()
	ctx := context.Background()

	// Create a temp file (not a directory)
	tmpFile := filepath.Join(t.TempDir(), "not-a-dir.txt")
	if err := os.WriteFile(tmpFile, []byte("hello"), 0644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	_, err := a.SendMessage(ctx, agent.Request{
		ConversationID: "conv-2",
		SessionID:      "sess-2",
		WorkDir:        tmpFile,
		Message:        "hello",
	}, func(agent.StreamEvent) {})
	if err == nil {
		t.Fatal("expected error for file as work dir")
	}
	if !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("error = %q, want to contain 'not a directory'", err.Error())
	}
}

func TestClaudeAgent_HasMCP(t *testing.T) {
	a := NewClaudeAgent()
	if a.HasMCP() {
		t.Error("expected no MCP by default")
	}
	a.MCPServerURL = "http://localhost:9090/mcp"
	if !a.HasMCP() {
		t.Error("expected MCP when URL is set")
	}
}

func TestBuildArgs_FirstTurn(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		SessionID: "sess-123",
	})

	expected := map[string]bool{
		"--output-format": false,
		"--input-format":  false,
		"--verbose":       false,
		"--tools":         false,
		"default":         false,
		"stream-json":     false,
		"--session-id":    false,
		"sess-123":        false,
	}

	for _, arg := range args {
		if _, ok := expected[arg]; ok {
			expected[arg] = true
		}
	}

	for key, found := range expected {
		if !found {
			t.Errorf("expected arg %q not found in args: %v", key, args)
		}
	}

	// Should not have --resume
	for _, arg := range args {
		if arg == "--resume" {
			t.Error("first turn should not have --resume")
		}
	}
}

func TestBuildArgs_ResumeTurn(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		Resume: "sess-123",
	})

	hasResume := false
	hasSessionID := false
	for i, arg := range args {
		if arg == "--resume" {
			hasResume = true
			// Next arg should be session ID
			if i+1 < len(args) && args[i+1] != "sess-123" {
				t.Errorf("resume arg = %q, want %q", args[i+1], "sess-123")
			}
		}
		if arg == "--session-id" {
			hasSessionID = true
		}
	}

	if !hasResume {
		t.Error("resume turn should have --resume")
	}
	if hasSessionID {
		t.Error("resume turn should not have --session-id")
	}
}

// TestBuildArgs_ForkSession verifies the CLI flag plumbing for forking:
// --fork-session must accompany --resume, and --resume-session-at must
// follow with the chosen assistant uuid. The resume-session-at flag is
// hidden in claude --help but accepted by the parser; this test guards
// against the order/name regressing.

func TestBuildArgs_ForkSession(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		Resume:              "parent-sid",
		ForkSession:         true,
		ResumeAtMessageUUID: "msg-uuid-1",
	})

	// Build a position map for easy assertions.
	pos := map[string]int{}
	for i, a := range args {
		pos[a] = i
	}
	for _, want := range []string{"--resume", "--fork-session", "--resume-session-at"} {
		if _, ok := pos[want]; !ok {
			t.Errorf("missing %q in args: %v", want, args)
		}
	}
	if pos["--resume"] >= pos["--fork-session"] {
		t.Errorf("--fork-session must come after --resume; got order: %v", args)
	}
	if pos["--fork-session"] >= pos["--resume-session-at"] {
		t.Errorf("--resume-session-at must come after --fork-session; got order: %v", args)
	}
	// Verify the values follow the flags.
	if i := pos["--resume"]; i+1 >= len(args) || args[i+1] != "parent-sid" {
		t.Errorf("expected --resume parent-sid; got: %v", args)
	}
	if i := pos["--resume-session-at"]; i+1 >= len(args) || args[i+1] != "msg-uuid-1" {
		t.Errorf("expected --resume-session-at msg-uuid-1; got: %v", args)
	}
}

// TestBuildArgs_ForkSessionWithoutAtMessage covers the degenerate case where
// the caller asked to fork but didn't specify a cut point. The CLI should
// still receive --fork-session (which forks at the current end), and no
// --resume-session-at flag.

func TestBuildArgs_ForkSessionWithoutAtMessage(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		Resume:      "parent-sid",
		ForkSession: true,
	})

	hasResumeAt := false
	hasFork := false
	for _, a := range args {
		if a == "--resume-session-at" {
			hasResumeAt = true
		}
		if a == "--fork-session" {
			hasFork = true
		}
	}
	if !hasFork {
		t.Errorf("expected --fork-session in args: %v", args)
	}
	if hasResumeAt {
		t.Errorf("--resume-session-at must not appear when ResumeAtMessageUUID is empty: %v", args)
	}
}

// TestBuildArgs_ForkSessionRequiresResume verifies that ForkSession alone
// (without Resume) does not produce --fork-session. The CLI rejects
// --fork-session without a resume target, so we mirror that constraint
// at the build-args layer.

func TestBuildArgs_ForkSessionRequiresResume(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		SessionID:           "new-sid",
		ForkSession:         true,
		ResumeAtMessageUUID: "msg-uuid-1",
	})
	for _, a := range args {
		if a == "--fork-session" || a == "--resume-session-at" {
			t.Errorf("fork flags must not be emitted without --resume: %v", args)
		}
	}
}

func TestBuildArgs_AllowedTools(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		SessionID:    "sess-123",
		AllowedTools: []string{"Bash", "Read", "Write", "Edit", "Grep", "Glob"},
	})

	hasAllowedTools := false
	toolSet := make(map[string]bool)
	for _, arg := range args {
		if arg == "--allowed-tools" {
			hasAllowedTools = true
			continue
		}
		toolSet[arg] = true
	}
	if !hasAllowedTools {
		t.Error("expected --allowed-tools in args")
	}
	for _, tool := range []string{"Bash", "Read", "Write", "Edit", "Grep", "Glob"} {
		if !toolSet[tool] {
			t.Errorf("missing tool %q in args: %v", tool, args)
		}
	}
}

func TestBuildArgs_WithMCPConfig(t *testing.T) {
	c := NewClaudeClient()
	args := c.buildArgs(QueryOptions{
		SessionID:     "sess-123",
		MCPConfigPath: "/tmp/mcp-config.json",
	})

	hasMCPConfig := false
	for i, arg := range args {
		if arg == "--mcp-config" {
			hasMCPConfig = true
			if i+1 < len(args) && args[i+1] != "/tmp/mcp-config.json" {
				t.Errorf("mcp-config path = %q, want %q", args[i+1], "/tmp/mcp-config.json")
			}
		}
	}
	if !hasMCPConfig {
		t.Error("expected --mcp-config in args")
	}
}

func TestMergeStandardClaudeAliases_FillsMissing(t *testing.T) {
	// CLI returned only Opus (with effort levels) — the merge should
	// synthesize Sonnet and Haiku, inheriting effort levels from the peer
	// so the UI shows EFFORT options for them too.
	cli := []agent.ModelInfo{
		{ID: "opus", Label: "Opus", SupportedEfforts: []string{"low", "medium", "high"}, DefaultEffort: "high"},
	}
	out := mergeStandardClaudeAliases(cli)
	got := make(map[string]agent.ModelInfo, len(out))
	for _, m := range out {
		got[m.ID] = m
	}
	for _, want := range []string{"opus", "sonnet", "haiku"} {
		if _, ok := got[want]; !ok {
			t.Errorf("merged list missing %q", want)
		}
	}
	if eff := got["sonnet"].SupportedEfforts; len(eff) != 3 || eff[0] != "low" {
		t.Errorf("sonnet should inherit peer efforts; got %v", eff)
	}
	if got["sonnet"].DefaultEffort != "high" {
		t.Errorf("sonnet default effort = %q, want %q", got["sonnet"].DefaultEffort, "high")
	}
}

func TestMergeStandardClaudeAliases_FromEmpty(t *testing.T) {
	// Probe failure path: nothing came back from the CLI. We still want all
	// three aliases so the picker isn't empty; they just have no effort
	// metadata.
	out := mergeStandardClaudeAliases(nil)
	if len(out) != 3 {
		t.Fatalf("len(out) = %d, want 3", len(out))
	}
	for i, want := range []string{"opus", "sonnet", "haiku"} {
		if out[i].ID != want {
			t.Errorf("out[%d].ID = %q, want %q", i, out[i].ID, want)
		}
		if len(out[i].SupportedEfforts) != 0 {
			t.Errorf("out[%d] should have no effort metadata when no peer is present", i)
		}
	}
}

func TestMergeStandardClaudeAliases_PreservesExisting(t *testing.T) {
	// All three already present — the merge must be a no-op.
	in := []agent.ModelInfo{
		{ID: "opus", Label: "Opus Live"},
		{ID: "sonnet", Label: "Sonnet Live"},
		{ID: "haiku", Label: "Haiku Live"},
	}
	out := mergeStandardClaudeAliases(in)
	if len(out) != 3 {
		t.Fatalf("len(out) = %d, want 3", len(out))
	}
	if out[1].Label != "Sonnet Live" {
		t.Errorf("preserved label lost; got %q", out[1].Label)
	}
}

// Regression: when the CLI returns long IDs like "claude-opus-4-7" with
// display label "Opus", the merge must NOT duplicate them as a separate
// stub keyed on the bare alias.

func TestMergeStandardClaudeAliases_LongIDsNotDuplicated(t *testing.T) {
	in := []agent.ModelInfo{
		{ID: "claude-opus-4-7", Label: "Opus"},
		{ID: "claude-haiku-4-5", Label: "Haiku"},
	}
	out := mergeStandardClaudeAliases(in)
	// Should have the two originals + one synthesized sonnet stub. No
	// duplicate Opus / Haiku rows.
	labels := []string{}
	for _, m := range out {
		labels = append(labels, m.Label)
	}
	if len(out) != 3 {
		t.Fatalf("len(out) = %d (labels=%v), want 3", len(out), labels)
	}
	seen := map[string]int{}
	for _, m := range out {
		seen[strings.ToLower(m.Label)]++
	}
	for word, n := range seen {
		if n > 1 {
			t.Errorf("%q appears %d times in merged list (labels=%v)", word, n, labels)
		}
	}
	// And sonnet must be present exactly once.
	if seen["sonnet"] != 1 {
		t.Errorf("expected one sonnet entry, got %d (labels=%v)", seen["sonnet"], labels)
	}
}
