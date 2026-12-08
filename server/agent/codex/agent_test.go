package codex

import (
	"context"
	"strings"
	"testing"

	"github.com/esonic/nexbox/agent"
)

func TestCodexAgent_New(t *testing.T) {
	a := NewCodexAgent()
	if a == nil {
		t.Fatal("expected non-nil CodexAgent")
	}
	if a.CLIPath != "codex" {
		t.Errorf("CLIPath = %q, want %q", a.CLIPath, "codex")
	}
}

func TestCodexAgent_ImplementsAgent(t *testing.T) {
	var _ agent.Agent = (*CodexAgent)(nil)
}

func TestCodexAgent_SendMessage_InvalidWorkDir(t *testing.T) {
	a := NewCodexAgent()
	ctx := context.Background()

	_, err := a.SendMessage(ctx, agent.Request{
		ConversationID: "conv-1",
		WorkDir:        "/nonexistent/path/does/not/exist",
		Message:        "test",
	}, func(agent.StreamEvent) {})

	if err == nil {
		t.Fatal("expected error for non-existent work dir")
	}
	if !strings.Contains(err.Error(), "work directory does not exist") {
		t.Errorf("error = %q, want to contain 'work directory does not exist'", err.Error())
	}
}
