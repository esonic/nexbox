package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSessionManager_GetOrCreate_New(t *testing.T) {
	sm := NewSessionManager()

	info := sm.GetOrCreate("proj-1", "session-1", "/tmp/repo")
	if info == nil {
		t.Fatal("expected non-nil SessionInfo")
	}
	if info.ProjectID != "proj-1" {
		t.Errorf("ProjectID = %q, want %q", info.ProjectID, "proj-1")
	}
	if info.SessionID != "session-1" {
		t.Errorf("SessionID = %q, want %q", info.SessionID, "session-1")
	}
	if info.WorkDir != "/tmp/repo" {
		t.Errorf("WorkDir = %q, want %q", info.WorkDir, "/tmp/repo")
	}
	if info.IsActive {
		t.Error("new session should not be active")
	}
}

func TestSessionManager_GetOrCreate_Existing(t *testing.T) {
	sm := NewSessionManager()

	// Create first
	first := sm.GetOrCreate("proj-1", "session-1", "/tmp/repo")
	first.IsActive = true

	// Get same project - should return existing
	second := sm.GetOrCreate("proj-1", "session-different", "/different/path")
	if second != first {
		t.Error("expected same SessionInfo instance for same project")
	}
	if second.SessionID != "session-1" {
		t.Error("existing session should not be overwritten")
	}
}

func TestSessionManager_SetActive(t *testing.T) {
	sm := NewSessionManager()
	sm.GetOrCreate("proj-1", "s1", "/tmp")

	sm.SetActive("proj-1", true)
	if !sm.IsActive("proj-1") {
		t.Error("expected active after SetActive(true)")
	}

	sm.SetActive("proj-1", false)
	if sm.IsActive("proj-1") {
		t.Error("expected inactive after SetActive(false)")
	}
}

func TestSessionManager_SetActive_Nonexistent(t *testing.T) {
	sm := NewSessionManager()
	// Should auto-create entry when setting active=true
	sm.SetActive("nonexistent", true)
	if !sm.IsActive("nonexistent") {
		t.Error("expected auto-created session to be active")
	}
	sm.SetActive("nonexistent", false)
	if sm.IsActive("nonexistent") {
		t.Error("expected session to be cleaned up after SetActive(false)")
	}
}

func TestSessionManager_TrySetActive(t *testing.T) {
	sm := NewSessionManager()
	if !sm.TrySetActive("session-1") {
		t.Fatal("first claim should succeed")
	}
	if sm.TrySetActive("session-1") {
		t.Fatal("second claim should fail while the session is active")
	}
	sm.SetActive("session-1", false)
	if !sm.TrySetActive("session-1") {
		t.Fatal("claim should succeed after the prior turn releases the session")
	}
}

func TestSessionManager_TrySetActiveConcurrent(t *testing.T) {
	sm := NewSessionManager()
	const contenders = 32
	results := make(chan bool, contenders)
	for i := 0; i < contenders; i++ {
		go func() { results <- sm.TrySetActive("session-1") }()
	}
	winners := 0
	for i := 0; i < contenders; i++ {
		if <-results {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("atomic claim winners = %d, want exactly 1", winners)
	}
}

func TestSessionManager_IsActive_Default(t *testing.T) {
	sm := NewSessionManager()
	if sm.IsActive("nonexistent") {
		t.Error("non-existent session should not be active")
	}
}

func TestSessionManager_Remove(t *testing.T) {
	sm := NewSessionManager()
	sm.GetOrCreate("proj-1", "s1", "/tmp")
	sm.SetActive("proj-1", true)

	sm.Remove("proj-1")

	if sm.IsActive("proj-1") {
		t.Error("removed session should not be active")
	}

	// GetOrCreate should create new
	info := sm.GetOrCreate("proj-1", "new-session", "/new/path")
	if info.SessionID != "new-session" {
		t.Errorf("after remove, should create new session, got %q", info.SessionID)
	}
}

func TestSessionManager_MultipleProjects(t *testing.T) {
	sm := NewSessionManager()

	sm.GetOrCreate("proj-1", "s1", "/repo1")
	sm.GetOrCreate("proj-2", "s2", "/repo2")

	sm.SetActive("proj-1", true)

	if !sm.IsActive("proj-1") {
		t.Error("proj-1 should be active")
	}
	if sm.IsActive("proj-2") {
		t.Error("proj-2 should not be active")
	}
}

func TestBuildStaticContext_Full(t *testing.T) {
	project := ProjectInfo{
		ID:          "proj-001",
		Name:        "Order Service",
		Description: "E-commerce order system",
		GitRepoPath: "/home/dev/order-service",
	}

	ctx := BuildStaticContext(project, "sess-001")

	mustContain := []string{
		"[Platform Context]",
		"You are working within the Nexbox AI platform.",
		"Project: Order Service",
		"Project Description: E-commerce order system",
		"Project ID: proj-001",
		"Working Directory: /home/dev/order-service",
	}

	for _, s := range mustContain {
		if !strings.Contains(ctx, s) {
			t.Errorf("context missing: %q", s)
		}
	}
}

func TestBuildStaticContext_NoDescription(t *testing.T) {
	project := ProjectInfo{
		ID:          "proj-002",
		Name:        "Simple App",
		GitRepoPath: "/tmp/app",
	}

	ctx := BuildStaticContext(project, "")

	if strings.Contains(ctx, "Project Description:") {
		t.Error("should not include Project Description when empty")
	}
	if !strings.Contains(ctx, "Project: Simple App") {
		t.Error("should include project name")
	}
}

func TestBuildDynamicContext_Empty(t *testing.T) {
	ctx := BuildDynamicContext(nil, nil, nil)
	if ctx != "" {
		t.Errorf("expected empty string for no refs, got %q", ctx)
	}
}

func TestBuildDynamicContext_ProjectOnly(t *testing.T) {
	proj := &ProjectInfo{ID: "proj-1", Name: "My Project", GitRepoPath: "/tmp/proj"}
	ctx := BuildDynamicContext(proj, nil, nil)

	mustContain := []string{
		"[Project: My Project | ID: proj-1 | Dir: /tmp/proj]",
	}
	for _, s := range mustContain {
		if !strings.Contains(ctx, s) {
			t.Errorf("context missing: %q", s)
		}
	}
	if strings.Contains(ctx, "[Session References]") {
		t.Error("should not include Session References when no refs")
	}
}

func TestBuildDynamicContext_TasksOnly(t *testing.T) {
	tasks := []TaskRef{
		{ID: "task-1", Title: "Fix bug", Priority: "high", Status: "open"},
		{ID: "task-2", Title: "Add feature", Priority: "medium", Status: "in_progress"},
	}

	ctx := BuildDynamicContext(nil, tasks, nil)

	mustContain := []string{
		"[Session References]",
		"Tasks:",
		"[ID: task-1] Fix bug (priority: high, status: open)",
		"[ID: task-2] Add feature (priority: medium, status: in_progress)",
	}

	for _, s := range mustContain {
		if !strings.Contains(ctx, s) {
			t.Errorf("context missing: %q", s)
		}
	}

	if strings.Contains(ctx, "Assets:") {
		t.Error("should not include Assets section when no assets")
	}
}

func TestBuildDynamicContext_AssetsOnly(t *testing.T) {
	assets := []AssetRef{
		{ID: "a-1", Type: "design_doc", Title: "API Design", Status: "draft"},
		{ID: "a-2", Type: "code_change", Title: "auth.go", Status: "approved"},
	}

	ctx := BuildDynamicContext(nil, nil, assets)

	mustContain := []string{
		"[Session References]",
		"Assets:",
		"[ID: a-1, Type: design_doc] API Design (status: draft)",
		"[ID: a-2, Type: code_change] auth.go (status: approved)",
	}

	for _, s := range mustContain {
		if !strings.Contains(ctx, s) {
			t.Errorf("context missing: %q", s)
		}
	}

	if strings.Contains(ctx, "Tasks:") {
		t.Error("should not include Tasks section when no tasks")
	}
}

func TestBuildDynamicContext_Both(t *testing.T) {
	tasks := []TaskRef{
		{ID: "task-1", Title: "Fix bug", Priority: "high", Status: "open"},
	}
	assets := []AssetRef{
		{ID: "a-1", Type: "design_doc", Title: "API Design", Status: "draft"},
	}

	ctx := BuildDynamicContext(nil, tasks, assets)

	mustContain := []string{
		"[Session References]",
		"Tasks:",
		"[ID: task-1] Fix bug",
		"Assets:",
		"[ID: a-1, Type: design_doc] API Design",
	}

	for _, s := range mustContain {
		if !strings.Contains(ctx, s) {
			t.Errorf("context missing: %q", s)
		}
	}
}

func TestBuildPrompt_NewSession(t *testing.T) {
	static := "[Static Context]\nYou are a helpful assistant."
	dynamic := "[Dynamic Context]\nTask: Fix bug"
	msg := "Hello, can you help?"

	prompt := BuildPrompt(static, dynamic, msg, true, nil)

	// Should contain all three parts
	if !strings.Contains(prompt, static) {
		t.Error("new session prompt should contain static context")
	}
	if !strings.Contains(prompt, dynamic) {
		t.Error("new session prompt should contain dynamic context")
	}
	if !strings.Contains(prompt, msg) {
		t.Error("prompt should contain message")
	}
}

func TestBuildPrompt_ResumedSession(t *testing.T) {
	static := "[Static Context]\nYou are a helpful assistant."
	dynamic := "[Dynamic Context]\nTask: Fix bug"
	msg := "Hello again"

	prompt := BuildPrompt(static, dynamic, msg, false, nil)

	// Should NOT contain static context on resume
	if strings.Contains(prompt, static) {
		t.Error("resumed session prompt should NOT contain static context")
	}
	// Should contain dynamic context
	if !strings.Contains(prompt, dynamic) {
		t.Error("resumed session prompt should contain dynamic context")
	}
	if !strings.Contains(prompt, msg) {
		t.Error("prompt should contain message")
	}
}

func TestBuildPrompt_NoDynamicContext(t *testing.T) {
	static := "[Static Context]\nYou are a helpful assistant."
	msg := "Just a message"

	prompt := BuildPrompt(static, "", msg, true, nil)

	if !strings.Contains(prompt, static) {
		t.Error("should contain static context")
	}
	if !strings.Contains(prompt, msg) {
		t.Error("should contain message")
	}
	// Check no double newlines from empty dynamic
	if strings.Contains(prompt, "\n\n\n\n") {
		t.Error("should not have excessive newlines when dynamic is empty")
	}
}

func TestBuildPrompt_EmptyStatic(t *testing.T) {
	dynamic := "[Session Refs]"
	msg := "Hello"

	prompt := BuildPrompt("", dynamic, msg, true, nil)

	if !strings.Contains(prompt, dynamic) {
		t.Error("should contain dynamic context")
	}
	if !strings.Contains(prompt, msg) {
		t.Error("should contain message")
	}
}

func TestStreamEvent_JSONRoundTrip(t *testing.T) {
	original := StreamEvent{
		Type:     EventToolStart,
		ToolID:   "call_123",
		ToolName: "Bash",
		Input:    `{"command": "ls -la"}`,
	}

	bytes, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var decoded StreamEvent
	if err := json.Unmarshal(bytes, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.Type != original.Type {
		t.Errorf("Type = %q, want %q", decoded.Type, original.Type)
	}
	if decoded.ToolID != original.ToolID {
		t.Errorf("ToolID = %q, want %q", decoded.ToolID, original.ToolID)
	}
	if decoded.ToolName != original.ToolName {
		t.Errorf("ToolName = %q, want %q", decoded.ToolName, original.ToolName)
	}
	if decoded.Input != original.Input {
		t.Errorf("Input = %q, want %q", decoded.Input, original.Input)
	}
}

func TestStreamEvent_Constants(t *testing.T) {
	// Verify constant values for documentation/API stability
	tests := map[string]string{
		EventTextDelta:  "text_delta",
		EventToolStart:  "tool_start",
		EventToolResult: "tool_result",
		EventThinking:   "thinking",
		EventError:      "error",
		EventDone:       "done",
		EventSystem:     "system",
	}

	for got, want := range tests {
		if got != want {
			t.Errorf("constant %q != %q", got, want)
		}
	}
}
