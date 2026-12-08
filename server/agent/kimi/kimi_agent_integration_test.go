package kimi

// End-to-end KimiAgent test against a real `kimi acp`.
//
// With the user's own Kimi login:
//
//	KIMI_INTEGRATION=1 go test -v -run TestKimiAgentIntegration -timeout 600s ./agent/kimi/
//
import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	pngenc "image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/testutil"
)

func TestKimiAgentIntegration(t *testing.T) {
	if os.Getenv("KIMI_INTEGRATION") == "" {
		t.Skip("set KIMI_INTEGRATION=1 (requires an authenticated kimi CLI)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()

	a := NewKimiAgent()
	a.Verbose = false
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "a.txt"), []byte("hello\nworld\n"), 0644); err != nil {
		t.Fatal(err)
	}

	models, source := a.ListSupportedModels(ctx)
	t.Logf("models (%s): %+v", source, models)

	first := &testutil.Recorder{}
	r1, err := a.SendMessage(ctx, agent.Request{
		WorkDir:       workDir,
		Effort:        "low",
		StaticContext: "[Test Context]",
		Message:       "Read a.txt, use the Edit tool to change 'world' to 'kimi', then run `cat a.txt` with Bash. Reply with one short sentence.",
	}, first.Callback)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	t.Logf("turn 1: %+v text=%q", r1, first.Text())
	if r1.SessionID == "" || !strings.HasPrefix(r1.Checkpoint, kimiCheckpointPrefix) {
		t.Fatalf("turn 1 result missing session/checkpoint: %+v", r1)
	}
	for _, name := range []string{"Read", "Edit", "Bash"} {
		if first.Find(agent.EventToolStart, func(e agent.StreamEvent) bool { return e.ToolName == name }) == nil {
			t.Errorf("no %s tool start", name)
		}
	}
	if edit := first.Find(agent.EventToolResult, func(e agent.StreamEvent) bool { return e.ToolName == "Edit" }); edit == nil || !strings.Contains(edit.Diff, "+kimi") {
		t.Errorf("edit result has no diff: %+v", edit)
	}
	if first.Find(agent.EventContextUsage, nil) == nil {
		t.Errorf("no context usage event")
	}
	if done := first.Find(agent.EventDone, nil); done == nil || done.Metadata["outputTokens"].(int) == 0 {
		t.Errorf("done event lacks usage: %+v", done)
	}

	second := &testutil.Recorder{}
	var asked string
	r2, err := a.SendMessage(ctx, agent.Request{
		WorkDir:   workDir,
		SessionID: r1.SessionID,
		Message:   "Use the AskUserQuestion tool to ask my favorite color with the options Red and Blue, then repeat my answer.",
		UserInputHandler: func(requestID, toolName, input string) (string, error) {
			asked = toolName + " " + input
			return `{"answers":{"What is your favorite color?":"Blue"}}`, nil
		},
	}, second.Callback)
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	t.Logf("turn 2: asked=%s text=%q", asked, second.Text())
	if !strings.HasPrefix(asked, kimiAskUserTool) || !strings.Contains(second.Text(), "Blue") {
		t.Errorf("question not answered through the handler: asked=%q", asked)
	}

	if _, err := a.SendMessage(ctx, agent.Request{WorkDir: workDir, Fork: &agent.ForkContext{SessionID: r1.SessionID, Checkpoint: r1.Checkpoint}, Message: "hi"}, func(agent.StreamEvent) {}); err == nil || !strings.Contains(err.Error(), "latest turn") {
		t.Errorf("fork from an older turn should be rejected, got %v", err)
	}
	forked := &testutil.Recorder{}
	r3, err := a.SendMessage(ctx, agent.Request{WorkDir: workDir, Fork: &agent.ForkContext{SessionID: r1.SessionID, Checkpoint: r2.Checkpoint}, Message: "Which color did I pick earlier? Answer with one word."}, forked.Callback)
	if err != nil {
		t.Fatalf("fork: %v", err)
	}
	if r3.SessionID == r1.SessionID || !strings.Contains(forked.Text(), "Blue") {
		t.Errorf("fork lost context or reused the parent: %+v text=%q", r3, forked.Text())
	}

	compacted := &testutil.Recorder{}
	if _, err := a.SendMessage(ctx, agent.Request{WorkDir: workDir, SessionID: r3.SessionID, Message: "/compact"}, compacted.Callback); err != nil {
		t.Fatalf("/compact: %v", err)
	}
	if compacted.Find(agent.EventSystem, func(e agent.StreamEvent) bool { return strings.HasPrefix(e.Content, "Compaction completed.") }) == nil {
		t.Errorf("/compact did not finish before the turn ended: %+v", compacted.Events())
	}

	if _, err := a.SendMessage(ctx, agent.Request{WorkDir: workDir, SessionID: "session_00000000-0000-0000-0000-000000000000", Message: "hi"}, func(agent.StreamEvent) {}); !errors.Is(err, agent.ErrSessionExpired) {
		t.Errorf("unknown session should expire, got %v", err)
	}

	mcpURL, mcpHeader := testutil.MCPServer(t)
	viaMCP := &testutil.Recorder{}
	if _, err := a.SendMessage(ctx, agent.Request{
		WorkDir:         workDir,
		ConversationID:  "conv-1",
		Message:         "Call the magic_number tool from the nexbox_test MCP server and reply with only the number it returns.",
		ExtraMCPServers: []agent.MCPServerEntry{{Key: "nexbox_test", Type: "http", URL: mcpURL, Headers: map[string]string{"X-Test": "yes"}}},
	}, viaMCP.Callback); err != nil {
		t.Fatalf("mcp turn: %v", err)
	}
	t.Logf("mcp turn text=%q header=%q", viaMCP.Text(), mcpHeader())
	if !strings.Contains(viaMCP.Text(), "4817") || mcpHeader() != "yes" {
		t.Errorf("MCP server was not attached: text=%q header=%q", viaMCP.Text(), mcpHeader())
	}

	imagePath := filepath.Join(t.TempDir(), "swatch.png")
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.RGBA{R: 255, A: 255}}, image.Point{}, draw.Src)
	var png bytes.Buffer
	if err := pngenc.Encode(&png, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imagePath, png.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	seen := &testutil.Recorder{}
	if _, err := a.SendMessage(ctx, agent.Request{WorkDir: workDir, Images: []string{imagePath}, Message: "What single color fills the attached image? Answer with one word, without using any tools."}, seen.Callback); err != nil {
		t.Fatalf("image turn: %v", err)
	}
	if !strings.Contains(strings.ToLower(seen.Text()), "red") {
		t.Errorf("image not seen: %q", seen.Text())
	}

	cancelCtx, stop := context.WithCancel(ctx)
	started := make(chan struct{}, 1)
	go func() {
		<-started
		stop()
	}()
	begin := time.Now()
	_, err = a.SendMessage(cancelCtx, agent.Request{WorkDir: workDir, SessionID: r3.SessionID, Message: "Run `sleep 60` with Bash, then say done."}, func(e agent.StreamEvent) {
		if e.Type == agent.EventToolStart {
			select {
			case started <- struct{}{}:
			default:
			}
		}
	})
	t.Logf("cancelled after %s: %v", time.Since(begin), err)
	if !errors.Is(err, context.Canceled) || time.Since(begin) > 50*time.Second {
		t.Errorf("cancel: err=%v after %s", err, time.Since(begin))
	}
}
