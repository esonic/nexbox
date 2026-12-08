package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/testutil"
)

// Run explicitly with a configured agy CLI. This submits two model prompts.
func TestAntigravityIntegration(t *testing.T) {
	if os.Getenv("AGY_INTEGRATION") == "" {
		t.Skip("set AGY_INTEGRATION=1 to run two prompts with the authenticated agy CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a := NewAntigravityAgent()
	models, source := a.ListSupportedModels(ctx)
	if source != "dynamic" || len(models) == 0 {
		t.Fatal("Antigravity did not advertise any models")
	}
	model := models[0]
	for _, entry := range models {
		if entry.IsDefault {
			model = entry
			break
		}
	}
	t.Logf("model: %s, supported thinking levels: %v", model.ID, model.SupportedEfforts)

	mcpURL, receivedHeader := testutil.MCPServer(t)
	req := agent.Request{
		WorkDir: t.TempDir(), Model: model.ID,
		ExtraMCPServers: []agent.MCPServerEntry{{
			Key: "nexbox_smoke", Type: "http", URL: mcpURL, Headers: map[string]string{"X-Test": "agy"},
		}},
		Message: "Call the MCP tool named magic_number from nexbox_smoke once and reply with just the number it returns. Do not call any other tool.",
		UserInputHandler: func(_, tool, value string) (string, error) {
			var input struct {
				Questions []agyQuestion `json:"questions"`
			}
			if tool == "AntigravityPermission" && json.Unmarshal([]byte(value), &input) == nil && len(input.Questions) == 1 {
				question := input.Questions[0]
				if strings.Contains(question.Prompt, "magic_number") {
					for _, option := range question.Options {
						if option.Description == "allow once" {
							return option.Label, nil
						}
					}
				}
			}
			return "", context.Canceled
		},
	}
	if len(model.SupportedEfforts) > 0 {
		req.Effort = model.SupportedEfforts[0]
	}
	first := &testutil.Recorder{}
	result, err := a.SendMessage(ctx, req, first.Callback)
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID == "" || !strings.Contains(first.Text(), "4817") || receivedHeader() != "agy" {
		t.Fatalf("first turn: session=%q text=%q MCP called=%v", result.SessionID, first.Text(), receivedHeader() == "agy")
	}
	if first.Find(agent.EventToolStart, nil) == nil || first.Find(agent.EventToolResult, nil) == nil {
		t.Fatal("MCP tool start or result was not streamed")
	}

	parentID := result.SessionID
	req.SessionID, err = a.ForkLatest(ctx, req.WorkDir, agent.ForkContext{
		SessionID: parentID, Checkpoint: result.Checkpoint,
	}, first.Text())
	if err != nil {
		t.Fatalf("fork latest reply: %v", err)
	}
	if req.SessionID == parentID {
		t.Fatal("fork reused the parent session ID")
	}
	req.Message = "Repeat the number you just answered with. Reply with just the number. Do not use tools."
	second := &testutil.Recorder{}
	result, err = a.SendMessage(ctx, req, second.Callback)
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != req.SessionID || strings.TrimSpace(second.Text()) != "4817" {
		t.Fatalf("resumed turn: session=%q text=%q", result.SessionID, second.Text())
	}
	t.Log("verified model discovery, HTTP MCP, and continuation of an independent native fork")
}

// Run explicitly to check full access and native steering with two short prompts.
func TestAntigravitySteeringIntegration(t *testing.T) {
	if os.Getenv("AGY_STEER_INTEGRATION") == "" {
		t.Skip("set AGY_STEER_INTEGRATION=1 to test native agy steering")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancel()
	a := NewAntigravityAgent()
	cwd := t.TempDir()
	rec := &testutil.Recorder{}
	injector := make(chan func(string) error, 1)
	permissions := make(chan string, 8)
	done := make(chan error, 1)
	go func() {
		_, err := a.SendMessage(ctx, agent.Request{
			WorkDir: cwd, Effort: "low",
			Message:           "In one synchronous shell tool call, run exactly: printf approved > approval-probe.txt && sleep 15. Run the command now and wait for it. Then give a short status.",
			RegisterInterject: func(inject func(string) error) { injector <- inject },
			UserInputHandler: func(_, tool, _ string) (string, error) {
				permissions <- tool
				return "", context.Canceled
			},
		}, rec.Callback)
		done <- err
	}()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case tool := <-permissions:
			t.Fatalf("unexpected user input request with full access: %s", tool)
		case err := <-done:
			t.Fatalf("turn stopped before steering: %v; text=%q", err, rec.Text())
		case <-ctx.Done():
			t.Fatalf("command did not start: %v; text=%q", ctx.Err(), rec.Text())
		case <-ticker.C:
		}
		body, err := os.ReadFile(filepath.Join(cwd, "approval-probe.txt"))
		if err == nil && string(body) == "approved" {
			break
		}
	}
	select {
	case inject := <-injector:
		if err := inject("Reply with exactly NEXBOX_STEERING_OK, with no other words and no further tools."); err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case tool := <-permissions:
		t.Fatalf("unexpected user input request with full access: %s", tool)
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if answer := rec.Text(); !strings.Contains(answer, "NEXBOX_STEERING_OK") {
		t.Fatalf("replacement prompt response was lost: %q", answer)
	}
	t.Log("verified shell tool ran without approval and the replacement prompt streamed in the same Nexbox turn")
}

// This test uses only ACP session setup. It does not submit a model prompt.
func TestAntigravitySkillDiscoveryIntegration(t *testing.T) {
	if os.Getenv("AGY_SKILLS_INTEGRATION") == "" {
		t.Skip("set AGY_SKILLS_INTEGRATION=1 to check native skill discovery without a model prompt")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a := NewAntigravityAgent()
	workDir := t.TempDir()
	skill := t.TempDir()
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: nexbox-marketplace-probe\ndescription: A harmless test skill for discovery.\n---\nReply with a short greeting.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(t.TempDir(), "skill-link")
	if err := os.Symlink(skill, installed); err != nil {
		t.Fatal(err)
	}
	root, err := prepareAgySkills(map[string]string{"nexbox-marketplace-probe": installed})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	client := a.newClient(root)
	defer client.Close()
	found := make(chan struct{}, 1)
	client.SetNotificationHandler(func(method string, params json.RawMessage) {
		if method != "session/update" {
			return
		}
		var update struct {
			Update struct {
				Type     string `json:"sessionUpdate"`
				Commands []struct {
					Name string `json:"name"`
				} `json:"availableCommands"`
			} `json:"update"`
		}
		if json.Unmarshal(params, &update) == nil && update.Update.Type == "available_commands_update" {
			for _, cmd := range update.Update.Commands {
				if cmd.Name == "nexbox-marketplace-probe" {
					select {
					case found <- struct{}{}:
					default:
					}
				}
			}
		}
	})
	init, err := initializeAgy(ctx, client, workDir, false)
	if err != nil {
		t.Fatal(err)
	}
	session, err := openAgySession(ctx, client, init.Capabilities, workDir, "", []map[string]interface{}{}, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAgySession(client, init.Capabilities, session.ID)
	select {
	case <-found:
		t.Log("native ACP command discovery listed the Marketplace skill")
	case <-ctx.Done():
		t.Fatal("Antigravity did not announce the linked Marketplace skill")
	}
}
