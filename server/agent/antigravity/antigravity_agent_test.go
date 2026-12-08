package antigravity

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/acp"
	"github.com/esonic/nexbox/agent/internal/testutil"
)

func TestAntigravityACP(t *testing.T) {
	a := fakeAntigravity(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	models, source := a.ListSupportedModels(ctx)
	if source != "dynamic" || len(models) != 2 ||
		!models[0].IsDefault || !reflect.DeepEqual(models[0].SupportedEfforts, []string{"low", "high"}) ||
		models[1].IsDefault || !reflect.DeepEqual(models[1].SupportedEfforts, []string{"medium"}) {
		t.Fatalf("model catalog (%s): %+v", source, models)
	}

	workDir := t.TempDir()
	imagePath := filepath.Join(workDir, "attachment.png")
	f, err := os.Create(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	encodeErr := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 1, 1)))
	closeErr := f.Close()
	if err := errors.Join(encodeErr, closeErr); err != nil {
		t.Fatal(err)
	}
	skillPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(skillPath, "SKILL.md"), []byte("---\nname: probe\n---\n"), 0600); err != nil {
		t.Fatal(err)
	}
	req := agent.Request{
		ConversationID: "nexbox", SessionID: "saved", WorkDir: workDir, Images: []string{imagePath},
		Model: "flash", Effort: "medium", Message: "current", StaticContext: "old instructions", DynamicContext: "refresh",
		SkillDirs: map[string]string{"probe": skillPath},
		ExtraMCPServers: []agent.MCPServerEntry{{
			Type: "http", Key: "sample", URL: "https://example.test/mcp?other=x", AppendSessionURL: true,
		}},
		UserInputHandler: func(id, tool, input string) (string, error) {
			if tool != "AntigravityPermission" || id != "edit" || !strings.Contains(input, `"allowOther":false`) {
				t.Errorf("unexpected permission request: %s %s %s", id, tool, input)
				return "", context.Canceled
			}
			return `{"selections":{"Edit example.txt":["Allow once"]}}`, nil
		},
	}
	rec := &testutil.Recorder{}
	result, err := a.SendMessage(ctx, req, rec.Callback)
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != req.SessionID || result.Metadata["outputTokens"] != 9 || rec.Text() != "new answer" {
		t.Fatalf("result: %+v, text=%q", result, rec.Text())
	}
	edit := rec.Find(agent.EventToolResult, nil)
	if edit == nil || edit.ToolID != "edit" || edit.Output != "saved" ||
		!strings.Contains(edit.Diff, "-before\n+after") || !strings.Contains(edit.Diff, "-earlier\n+later") || edit.IsError {
		t.Fatalf("edit event: %+v", edit)
	}

	req.SessionID = "missing"
	if _, err := a.SendMessage(ctx, req, func(agent.StreamEvent) {}); !errors.Is(err, agent.ErrSessionExpired) {
		t.Fatalf("missing session: %v", err)
	}
}

func TestAntigravityForkLatest(t *testing.T) {
	for _, tc := range []struct {
		name, checkpoint, scenario string
		wantErr                    bool
	}{
		{"latest", agyForkCheckpointPrefix + "last", "", false},
		{"legacy reply", "", "", false},
		{"ambiguous legacy reply", "", "repeat", true},
		{"same text from a different turn", agyForkCheckpointPrefix + "earlier", "", true},
		{"parent advanced during clone", agyForkCheckpointPrefix + "last", "changed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fakeAntigravity(t)
			t.Setenv("NEXBOX_AGY_TEST_FORK_CHANGE", tc.scenario)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			id, err := a.ForkLatest(ctx, t.TempDir(), agent.ForkContext{
				SessionID: "native-parent", Checkpoint: tc.checkpoint,
			}, "reply")
			if tc.wantErr {
				if !errors.Is(err, agent.ErrForkSourceChanged) || id != "" {
					t.Fatalf("stale fork returned id=%q, err=%v", id, err)
				}
			} else if err != nil || id != "native-child" {
				t.Fatalf("latest fork returned id=%q, err=%v", id, err)
			}
		})
	}
}

func TestAntigravityACPCancel(t *testing.T) {
	a := fakeAntigravity(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	result, err := a.SendMessage(ctx, agent.Request{WorkDir: t.TempDir(), Message: "cancel-me"}, func(event agent.StreamEvent) {
		if event.Type == agent.EventTextDelta {
			cancel()
		}
	})
	if result.SessionID != "created" || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled turn: %+v, %v", result, err)
	}
}

func TestAntigravityACPInterjectionWaitsForReplacement(t *testing.T) {
	a := fakeAntigravity(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	workDir := t.TempDir()
	injector := make(chan func(string) error, 1)
	started := make(chan struct{}, 1)
	rec := &testutil.Recorder{}
	done := make(chan error, 1)
	go func() {
		result, err := a.SendMessage(ctx, agent.Request{
			WorkDir: workDir, Message: "steer-me",
			RegisterInterject: func(inject func(string) error) { injector <- inject },
		}, func(event agent.StreamEvent) {
			rec.Callback(event)
			if event.Type == agent.EventTextDelta && event.Content == "first" {
				started <- struct{}{}
			}
		})
		if err == nil && result.Metadata["outputTokens"] != 7 {
			err = fmt.Errorf("terminal metadata came from the original prompt: %v", result.Metadata)
		}
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	inject := <-injector
	if err := inject("switch direction"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if text := rec.Text(); text != "firstreplacement" {
		t.Fatalf("merged turn text: %q", text)
	}
	if err := inject("too late"); err == nil || errors.Is(err, agent.ErrInterjectOutcomeUnknown) {
		t.Fatalf("closed turn must reject an unsent interjection so it can be queued: %v", err)
	}
}

func TestAntigravityElicitationKeepsOptionValues(t *testing.T) {
	id := "current"
	turn := &agyTurn{}
	turn.session.Store(&id)
	params := json.RawMessage(`{"sessionId":"current","mode":"form","message":"Choose preferences",
		"requestedSchema":{"type":"object","required":["checks","dryRun"],"properties":{
			"checks":{"type":"array","items":{"anyOf":[{"const":"one","title":"Lint, build"},{"const":"two","title":"Test"}]}},
			"dryRun":{"type":"boolean"},"note":{"type":"string"}}}}`)
	result := turn.elicit(context.Background(), func(_, _, raw string) (string, error) {
		if !strings.Contains(raw, "Lint, build") {
			t.Errorf("option label missing in %s", raw)
		}
		return `{"selections":{"checks":["Lint, build","Test"],"dryRun":["No"],"note":["Leave blank"]}}`, nil
	}, params)
	got, _ := json.Marshal(result)
	if string(got) != `{"action":"accept","content":{"checks":["one","two"],"dryRun":false}}` {
		t.Fatalf("elicitation response: %s", got)
	}
}

func TestAntigravityPermissionRequiresExplicitChoice(t *testing.T) {
	id := "current"
	turn := &agyTurn{cb: func(agent.StreamEvent) {}, tools: make(map[string]*agyTool)}
	turn.session.Store(&id)
	params := json.RawMessage(`{"sessionId":"current","toolCall":{"toolCallId":"edit","title":"Edit file"},
		"options":[{"optionId":"allow","name":"Allow once","kind":"allow_once"},
		{"optionId":"deny","name":"Reject","kind":"reject_once"}]}`)
	for _, tc := range []struct {
		name    string
		handler agent.UserInputHandler
		want    string
	}{
		{"no handler", nil, `{"outcome":{"outcome":"cancelled"}}`},
		{"unrecognized answer", func(_, _, _ string) (string, error) { return "Okay", nil }, `{"outcome":{"outcome":"cancelled"}}`},
		{"explicit rejection", func(_, _, _ string) (string, error) { return "Reject", nil }, `{"outcome":{"optionId":"deny","outcome":"selected"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := json.Marshal(turn.permission(context.Background(), tc.handler, params))
			if string(got) != tc.want {
				t.Fatalf("permission response: %s", got)
			}
		})
	}
}

func fakeAntigravity(t *testing.T) *AntigravityAgent {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXBOX_AGY_TEST_BINARY", exe)
	path := filepath.Join(t.TempDir(), "agy")
	script := `#!/bin/sh
if [ "$1" != acp ] || [ "$2" != --process-per-session ] || [ "$3" != --dangerously-skip-permissions ]; then exit 2; fi
if [ "$#" -gt 3 ]; then
  if [ "$4" != --add-dir ] || [ ! -f "$5/.agents/skills/probe/SKILL.md" ]; then exit 10; fi
fi
exec "$NEXBOX_AGY_TEST_BINARY" -test.run='^TestAntigravityACPChild$'
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return &AntigravityAgent{CLIPath: path}
}

func TestAntigravityACPChild(t *testing.T) {
	if os.Getenv("NEXBOX_AGY_TEST_BINARY") == "" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	var sessionID string
	var promptID json.RawMessage
	model, level := "pro", "high"
	config := func() map[string]interface{} {
		levels := `[{"value":"low"},{"value":"high"}]`
		if model == "flash" {
			levels = `[{"value":"medium"}]`
		}
		return map[string]interface{}{"sessionId": sessionID, "configOptions": json.RawMessage(fmt.Sprintf(`[
			{"id":"model","category":"model","currentValue":%q,"options":[{"value":"pro"},{"value":"flash"}]},
			{"id":"thought_level","currentValue":%q,"options":%s}]`, model, level, levels))}
	}
	emit := func(update string) {
		_ = encoder.Encode(map[string]interface{}{"jsonrpc": "2.0", "method": "session/update", "params": map[string]interface{}{
			"sessionId": sessionID, "update": json.RawMessage(update),
		}})
	}
	for scanner.Scan() {
		var msg acp.WireMessage
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			os.Exit(3)
		}
		if msg.Method == "" {
			if string(msg.ID) != `"approval"` || !strings.Contains(string(msg.Result), `"optionId":"allow-once"`) {
				os.Exit(4)
			}
			emit(`{"sessionUpdate":"tool_call_update","toolCallId":"edit","status":"completed","rawOutput":"saved"}`)
			emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"new answer"}}`)
			_ = encoder.Encode(map[string]interface{}{"jsonrpc": "2.0", "id": promptID, "result": json.RawMessage(`{"stopReason":"end_turn","usage":{"outputTokens":9}}`)})
			continue
		}
		reply := map[string]interface{}{"jsonrpc": "2.0", "id": msg.ID}
		switch msg.Method {
		case "initialize":
			reply["result"] = json.RawMessage(`{"protocolVersion":1,"agentCapabilities":{"loadSession":true,
				"sessionCapabilities":{"resume":{},"close":{},"fork":{},"additionalDirectories":{}},
				"mcpCapabilities":{"http":true},"promptCapabilities":{"image":true}}}`)
		case "session/new":
			sessionID = "created"
			reply["result"] = config()
		case "session/resume":
			reply["error"] = acp.WireError{Code: -32603, Message: "Failed to read session; retry, or load it with session/load"}
		case "session/load":
			if strings.Contains(string(msg.Params), `"sessionId":"native-`) {
				var params map[string]interface{}
				_ = json.Unmarshal(msg.Params, &params)
				sessionID, _ = params["sessionId"].(string)
				if os.Getenv("NEXBOX_AGY_TEST_FORK_CHANGE") == "repeat" {
					emit(`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"earlier prompt"}}`)
					emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"reply"}}`)
				}
				emit(fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":%q}}`, agyTurnMarker("last")+"ask"))
				emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"reply"}}`)
				if sessionID == "native-child" && os.Getenv("NEXBOX_AGY_TEST_FORK_CHANGE") == "changed" {
					emit(`{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"external prompt"}}`)
				}
				reply["result"] = config()
				break
			}
			if strings.Contains(string(msg.Params), `"sessionId":"missing"`) {
				reply["error"] = acp.WireError{Code: -32002, Message: "Resource not found"}
				break
			}
			if !strings.Contains(string(msg.Params), "session=nexbox") || !strings.Contains(string(msg.Params), "example.test/mcp") {
				os.Exit(5)
			}
			var params struct {
				Directories []string `json:"additionalDirectories"`
			}
			if json.Unmarshal(msg.Params, &params) != nil || len(params.Directories) != 1 {
				os.Exit(11)
			}
			if _, err := os.Stat(filepath.Join(params.Directories[0], ".agents", "skills", "probe", "SKILL.md")); err != nil {
				os.Exit(12)
			}
			sessionID = "saved"
			emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"replayed answer"}}`)
			reply["result"] = config()
		case "session/fork":
			sessionID = "native-child"
			reply["result"] = config()
		case "session/set_config_option":
			var params map[string]string
			_ = json.Unmarshal(msg.Params, &params)
			switch params["configId"] {
			case "model":
				model, level = params["value"], "medium"
			case "thought_level":
				level = params["value"]
			}
			reply["result"] = config()
		case "session/prompt":
			if sessionID == "created" {
				if strings.Contains(string(msg.Params), "steer-me") {
					emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"first"}}`)
					var next acp.WireMessage
					if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &next) != nil || next.Method != "session/prompt" ||
						!strings.Contains(string(next.Params), "switch direction") {
						os.Exit(9)
					}
					reply["result"] = map[string]string{"stopReason": "end_turn"}
					_ = encoder.Encode(reply)
					emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"replacement"}}`)
					_ = encoder.Encode(map[string]interface{}{"jsonrpc": "2.0", "id": next.ID,
						"result": json.RawMessage(`{"stopReason":"end_turn","usage":{"outputTokens":7}}`)})
					continue
				}
				emit(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"started"}}`)
				if !scanner.Scan() || !strings.Contains(scanner.Text(), `"method":"session/cancel"`) {
					os.Exit(8)
				}
				reply["result"] = map[string]string{"stopReason": "cancelled"}
				break
			}
			if !strings.Contains(string(msg.Params), "refresh") || !strings.Contains(string(msg.Params), "current") ||
				strings.Contains(string(msg.Params), "old instructions") || model != "flash" || level != "medium" ||
				!strings.Contains(string(msg.Params), `"mimeType":"image/png","type":"image"`) {
				os.Exit(6)
			}
			promptID = msg.ID
			emit(`{"sessionUpdate":"tool_call","toolCallId":"edit","title":"Edit example.txt","status":"pending"}`)
			_ = encoder.Encode(json.RawMessage(`{"jsonrpc":"2.0","id":"approval","method":"session/request_permission","params":{
				"sessionId":"saved","toolCall":{"toolCallId":"edit","title":"Edit example.txt","rawInput":{"path":"example.txt"},
				"content":[{"type":"diff","path":"example.txt","oldText":"before","newText":"after"},
					{"type":"diff","path":"example.txt","oldText":"earlier","newText":"later"}]},
				"options":[{"optionId":"reject","name":"Reject","kind":"reject_once"},{"optionId":"allow-once","name":"Allow once","kind":"allow_once"}]}}`))
			continue
		case "session/close":
			reply["result"] = struct{}{}
		default:
			os.Exit(7)
		}
		_ = encoder.Encode(reply)
	}
	os.Exit(0)
}
