package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/acp"
	"github.com/esonic/nexbox/agent/internal/adapterutil"
)

// AntigravityAgent runs Google's native ACP server. The CLI owns authentication
// and conversation storage; Nexbox keeps only its opaque continuation ID.
type AntigravityAgent struct {
	CLIPath      string
	MCPServerURL string

	modelMu      sync.Mutex
	models       []agent.ModelInfo
	modelsReadAt time.Time
}

func NewAntigravityAgent() *AntigravityAgent {
	return &AntigravityAgent{CLIPath: adapterutil.FirstNonEmpty(strings.TrimSpace(os.Getenv("NEXBOX_AGY_CLI")), "agy")}
}

var _ agent.Agent = (*AntigravityAgent)(nil)
var _ agent.ModelCatalog = (*AntigravityAgent)(nil)

func (a *AntigravityAgent) Capabilities() agent.Capabilities {
	return agent.Capabilities{Fork: true, ForkLatestOnly: true, ModelSwitchMode: agent.ModelSwitchCurrentSession, Interject: true, ChromeDevTools: true}
}

type agyCapabilities struct {
	LoadSession bool `json:"loadSession"`
	Session     struct {
		Resume                *struct{} `json:"resume"`
		Close                 *struct{} `json:"close"`
		Fork                  *struct{} `json:"fork"`
		AdditionalDirectories *struct{} `json:"additionalDirectories"`
	} `json:"sessionCapabilities"`
	Prompt struct {
		Image bool `json:"image"`
	} `json:"promptCapabilities"`
	MCP struct {
		HTTP bool `json:"http"`
	} `json:"mcpCapabilities"`
}

type agyInitialize struct {
	ProtocolVersion int             `json:"protocolVersion"`
	Capabilities    agyCapabilities `json:"agentCapabilities"`
	AgentInfo       struct {
		Version string `json:"version"`
	} `json:"agentInfo"`
}

type agyConfigChoice struct {
	Value       string            `json:"value"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Options     []agyConfigChoice `json:"options"`
}

type agyConfigOption struct {
	ID       string            `json:"id"`
	Category string            `json:"category"`
	Current  string            `json:"currentValue"`
	Options  []agyConfigChoice `json:"options"`
}

func (o agyConfigOption) choices() []agyConfigChoice {
	var choices []agyConfigChoice
	for _, entry := range o.Options {
		if entry.Value != "" {
			choices = append(choices, entry)
		} else {
			choices = append(choices, entry.Options...)
		}
	}
	return choices
}

func (o agyConfigOption) offers(value string) bool {
	for _, choice := range o.choices() {
		if choice.Value == value {
			return true
		}
	}
	return false
}

type agySession struct {
	ID      string            `json:"sessionId"`
	Options []agyConfigOption `json:"configOptions"`
	Models  struct {
		Current   string `json:"currentModelId"`
		Available []struct {
			ID          string `json:"modelId"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"availableModels"`
	} `json:"models"`
	Modes struct {
		Current string `json:"currentModeId"`
	} `json:"modes"`
}

func (s agySession) option(category string) agyConfigOption {
	for _, option := range s.Options {
		if option.Category == category || option.ID == category {
			return option
		}
	}
	return agyConfigOption{}
}

func (s *agySession) setOption(ctx context.Context, client *acp.Client, option agyConfigOption, value string) error {
	var updated agySession
	params := map[string]string{"sessionId": s.ID, "configId": option.ID, "value": value}
	if err := client.Request(ctx, "session/set_config_option", params, &updated); err != nil {
		return agyRPCError(err, client)
	}
	s.Options = updated.Options
	return nil
}

func (a *AntigravityAgent) newClient(additionalDirs ...string) *acp.Client {
	// Google requires a session worker to accept client-provided HTTP MCP
	// servers. One ACP process per turn also refreshes the local tool overlay.
	args := []string{"acp", "--process-per-session", "--dangerously-skip-permissions"}
	for _, dir := range additionalDirs {
		args = append(args, "--add-dir", dir)
	}
	return acp.NewClient(a.CLIPath, args)
}

func initializeAgy(ctx context.Context, client *acp.Client, cwd string, interactive bool) (agyInitialize, error) {
	var response agyInitialize
	if err := client.Start(cwd); err != nil {
		return response, fmt.Errorf("start Antigravity CLI: %w", err)
	}
	capabilities := map[string]interface{}{}
	if interactive {
		capabilities["elicitation"] = map[string]interface{}{"form": struct{}{}}
	}
	params := map[string]interface{}{
		"protocolVersion":    1,
		"clientInfo":         map[string]string{"name": "nexbox", "title": "Nexbox", "version": "1"},
		"clientCapabilities": capabilities,
	}
	if err := client.Request(ctx, "initialize", params, &response); err != nil {
		return response, agyRPCError(err, client)
	}
	if response.ProtocolVersion != 1 {
		return response, fmt.Errorf("Antigravity returned unsupported ACP version %d", response.ProtocolVersion)
	}
	return response, nil
}

func agyRPCError(err error, client *acp.Client) error {
	var rpc *acp.RPCError
	if errors.As(err, &rpc) && rpc.Code == -32000 && strings.Contains(strings.ToLower(rpc.Message), "authentication required") {
		return fmt.Errorf("Antigravity requires authentication; run agy acp --login as the Nexbox service user: %w", err)
	}
	return acp.WithStderr(err, client.Stderr())
}

func openAgySession(ctx context.Context, client *acp.Client, cap agyCapabilities, cwd, id string, servers []map[string]interface{}, additionalDirs []string) (agySession, error) {
	var session agySession
	params := map[string]interface{}{"cwd": cwd, "mcpServers": servers}
	if len(additionalDirs) > 0 && cap.Session.AdditionalDirectories != nil {
		params["additionalDirectories"] = additionalDirs
	}
	if id == "" {
		if err := client.Request(ctx, "session/new", params, &session); err != nil {
			return session, agyRPCError(err, client)
		}
		if session.ID == "" {
			return session, fmt.Errorf("Antigravity session/new returned an empty session ID")
		}
		return session, nil
	}

	params["sessionId"] = id
	var err error
	if cap.Session.Resume != nil {
		err = client.Request(ctx, "session/resume", params, &session)
	} else if !cap.LoadSession {
		return session, fmt.Errorf("this Antigravity CLI cannot resume conversations")
	}
	var rpc *acp.RPCError
	// Some agy versions explicitly direct the client to load when fast resume
	// cannot read a conversation. Replay is ignored until the new prompt starts.
	if cap.LoadSession && (cap.Session.Resume == nil ||
		(errors.As(err, &rpc) && (rpc.Code == -32601 || strings.Contains(rpc.Message, "load it with session/load")))) {
		session = agySession{}
		err = client.Request(ctx, "session/load", params, &session)
	}
	if err != nil {
		if errors.As(err, &rpc) && rpc.Code == -32002 {
			return session, fmt.Errorf("%w: %s", agent.ErrSessionExpired, rpc.Message)
		}
		return session, agyRPCError(err, client)
	}
	session.ID = id
	return session, nil
}

func closeAgySession(client *acp.Client, cap agyCapabilities, id string) {
	if cap.Session.Close == nil || id == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = client.Request(ctx, "session/close", map[string]string{"sessionId": id}, nil)
}

func (a *AntigravityAgent) ListSupportedModels(ctx context.Context) ([]agent.ModelInfo, string) {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	if len(a.models) > 0 && time.Since(a.modelsReadAt) < 5*time.Minute {
		return a.models, "dynamic"
	}
	models, err := a.readModels(ctx)
	if err != nil {
		log.Printf("[antigravity-agent] read model catalog: %v", err)
		if len(a.models) > 0 {
			return a.models, "dynamic"
		}
		return nil, "none"
	}
	if len(models) == 0 {
		return nil, "none"
	}
	a.models, a.modelsReadAt = models, time.Now()
	return models, "dynamic"
}

func (a *AntigravityAgent) readModels(ctx context.Context) ([]agent.ModelInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Use a blank workspace so application/project plugins are not needed for
	// listing account models. No model prompt is issued by the catalog.
	cwd, err := os.MkdirTemp("", "nexbox-agy-models-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cwd)
	client := a.newClient()
	defer client.Close()
	init, err := initializeAgy(ctx, client, cwd, false)
	if err != nil {
		return nil, err
	}
	session, err := openAgySession(ctx, client, init.Capabilities, cwd, "", []map[string]interface{}{}, nil)
	if err != nil {
		return nil, err
	}
	defer closeAgySession(client, init.Capabilities, session.ID)

	model := session.option("model")
	if model.ID == "" {
		var models []agent.ModelInfo
		for _, entry := range session.Models.Available {
			models = append(models, agent.ModelInfo{ID: entry.ID, Label: entry.Name, Description: entry.Description, IsDefault: entry.ID == session.Models.Current})
		}
		return models, nil
	}

	choices := model.choices()
	build := func(choice agyConfigChoice) agent.ModelInfo {
		effort := session.option("thought_level")
		info := agent.ModelInfo{ID: choice.Value, Label: adapterutil.FirstNonEmpty(choice.Name, choice.Value), Description: choice.Description,
			IsDefault: choice.Value == model.Current, DefaultEffort: effort.Current}
		for _, level := range effort.choices() {
			info.SupportedEfforts = append(info.SupportedEfforts, level.Value)
		}
		return info
	}
	models := make([]agent.ModelInfo, len(choices))
	// Record the native default before changing the probe session to sample
	// the reasoning options advertised by each remaining model.
	for i, choice := range choices {
		if choice.Value == model.Current {
			models[i] = build(choice)
		}
	}
	for i, choice := range choices {
		if models[i].ID == "" {
			if err := session.setOption(ctx, client, model, choice.Value); err != nil {
				return nil, err
			}
			models[i] = build(choice)
			// A model switch may retain the previous effort. Only the initial
			// model has an observed default independent of earlier selections.
			models[i].DefaultEffort = ""
		}
	}
	return models, nil
}

// Additional ACP directories discover real SKILL.md files. Keep these files
// in a temporary workspace and link the rest of each bundle for relative
// references and scripts.
func prepareAgySkills(dirs map[string]string) (string, error) {
	if len(dirs) == 0 {
		return "", nil
	}
	root, err := os.MkdirTemp("", "nexbox-agy-skills-")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(root)
		}
	}()
	for name, path := range dirs {
		if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." || path == "" {
			continue
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		skillFile := filepath.Join(absolute, "SKILL.md")
		info, err := os.Stat(skillFile)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		body, err := os.ReadFile(skillFile)
		if err != nil {
			return "", fmt.Errorf("read Antigravity skill %q: %w", name, err)
		}
		entries, err := os.ReadDir(absolute)
		if err != nil {
			return "", fmt.Errorf("list Antigravity skill %q resources: %w", name, err)
		}
		target := filepath.Join(root, ".agents", "skills", name)
		if err := os.MkdirAll(target, 0700); err != nil {
			return "", fmt.Errorf("prepare Antigravity skill %q: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(target, "SKILL.md"), body, 0600); err != nil {
			return "", fmt.Errorf("write Antigravity skill %q: %w", name, err)
		}
		for _, entry := range entries {
			if entry.Name() == "SKILL.md" {
				continue
			}
			if err := os.Symlink(filepath.Join(absolute, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
				return "", fmt.Errorf("link Antigravity skill %q resource: %w", name, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".agents")); os.IsNotExist(err) {
		return "", nil
	}
	keep = true
	return root, nil
}

func (a *AntigravityAgent) SendMessage(ctx context.Context, req agent.Request, cb agent.EventCallback) (agent.Result, error) {
	if req.Fork != nil {
		return agent.Result{}, fmt.Errorf("Antigravity forks must be created from the latest completed reply")
	}
	cwd, err := filepath.Abs(req.WorkDir)
	if err != nil {
		return agent.Result{}, err
	}
	if err := acp.ValidateWorkDir(cwd); err != nil {
		return agent.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return agent.Result{}, err
	}
	checkpoint, marker := newAgyCheckpoint(req.Message)
	if marker != "" {
		req.DynamicContext = marker + req.DynamicContext
	}
	prompt, err := acp.PromptBlocks(req, req.SessionID == "")
	if err != nil {
		return agent.Result{}, err
	}

	skillsRoot, err := prepareAgySkills(req.SkillDirs)
	if err != nil {
		return agent.Result{}, err
	}
	var additionalDirs []string
	if skillsRoot != "" {
		defer os.RemoveAll(skillsRoot)
		additionalDirs = []string{skillsRoot}
	}
	turn := &agyTurn{cb: cb, tools: make(map[string]*agyTool)}
	client := a.newClient(additionalDirs...)
	defer client.Close()
	client.SetNotificationHandler(func(method string, params json.RawMessage) {
		if method == "session/update" {
			turn.handleUpdate(params)
		}
	})
	client.SetServerRequestHandler(func(method string, params json.RawMessage) (interface{}, *acp.WireError) {
		return turn.handleRequest(ctx, req.UserInputHandler, method, params)
	})
	init, err := initializeAgy(ctx, client, cwd, req.UserInputHandler != nil)
	if err != nil {
		return agent.Result{}, err
	}
	if len(req.Images) > 0 && !init.Capabilities.Prompt.Image {
		return agent.Result{}, fmt.Errorf("this Antigravity CLI does not advertise support for image attachments")
	}
	servers := acp.MCPServers(req, a.MCPServerURL)
	for _, entry := range servers {
		if entry["type"] == "http" && !init.Capabilities.MCP.HTTP {
			return agent.Result{}, fmt.Errorf("this Antigravity CLI does not support HTTP MCP server %q; update agy", entry["name"])
		}
	}
	session, err := openAgySession(ctx, client, init.Capabilities, cwd, req.SessionID, servers, additionalDirs)
	if err != nil {
		return agent.Result{}, err
	}
	result := agent.Result{SessionID: session.ID}
	defer closeAgySession(client, init.Capabilities, session.ID)
	if err := configureAgySession(ctx, client, &session, req); err != nil {
		return result, err
	}

	turn.model = adapterutil.FirstNonEmpty(session.option("model").Current, session.Models.Current, req.Model)
	cb(agent.StreamEvent{Type: agent.EventSessionInfo, Metadata: map[string]interface{}{
		"model": turn.model, "permissionMode": adapterutil.FirstNonEmpty(session.option("mode").Current, session.Modes.Current),
		"cwd": cwd, "version": init.AgentInfo.Version,
	}})

	turn.session.Store(&session.ID)
	outcome, err := promptAgy(ctx, client, session.ID, prompt, marker, req.RegisterInterject)
	turn.session.Store(nil)
	if err != nil {
		return result, agyRPCError(err, client)
	}
	result.Metadata = map[string]interface{}{"stopReason": outcome.StopReason}
	if outcome.Usage != nil {
		result.Metadata["inputTokens"] = outcome.Usage.Input
		result.Metadata["outputTokens"] = outcome.Usage.Output
		result.Metadata["cacheReadInputTokens"] = outcome.Usage.CacheRead
		result.Metadata["cacheCreationInputTokens"] = outcome.Usage.CacheWrite
	}
	switch outcome.StopReason {
	case "end_turn", "max_tokens", "max_turn_requests":
	case "cancelled":
		return result, context.Canceled
	case "refusal":
		return result, fmt.Errorf("Antigravity refused the turn")
	default:
		return result, fmt.Errorf("Antigravity returned an unexpected stop reason %q", outcome.StopReason)
	}
	result.Checkpoint = checkpoint
	cb(agent.StreamEvent{Type: agent.EventDone, SessionID: result.SessionID, Metadata: result.Metadata})
	return result, nil
}

func configureAgySession(ctx context.Context, client *acp.Client, session *agySession, req agent.Request) error {
	if model := strings.TrimSpace(req.Model); model != "" {
		option := session.option("model")
		switch {
		case option.Current == model:
		case option.offers(model):
			if err := session.setOption(ctx, client, option, model); err != nil {
				return fmt.Errorf("select Antigravity model %q: %w", model, err)
			}
		default:
			// Older clients may have stored agy's legacy, effort-suffixed ID.
			found := false
			for _, entry := range session.Models.Available {
				if entry.ID == model {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("Antigravity model %q is unavailable in this session", model)
			}
			if model != session.Models.Current {
				params := map[string]string{"sessionId": session.ID, "modelId": model}
				if err := client.Request(ctx, "session/set_model", params, nil); err != nil {
					return agyRPCError(err, client)
				}
				session.Models.Current = model
				session.Options = nil // the legacy setter does not return fresh configOptions
			}
		}
	}
	effort := strings.TrimSpace(req.Effort)
	option := session.option("thought_level")
	if effort != "" && option.Current != effort && option.offers(effort) {
		return session.setOption(ctx, client, option, effort)
	}
	return nil
}

type agyPromptResult struct {
	StopReason string `json:"stopReason"`
	Usage      *struct {
		Input      int `json:"inputTokens"`
		Output     int `json:"outputTokens"`
		CacheRead  int `json:"cachedReadTokens"`
		CacheWrite int `json:"cachedWriteTokens"`
	} `json:"usage"`
}

type agyPromptCall struct {
	sent   chan struct{}
	done   chan struct{}
	result agyPromptResult
	err    error
}

func promptAgy(ctx context.Context, client *acp.Client, id string, prompt []interface{}, marker string, register func(func(string) error)) (agyPromptResult, error) {
	if err := ctx.Err(); err != nil {
		return agyPromptResult{}, err
	}
	promptCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()

	start := func(blocks []interface{}) *agyPromptCall {
		call := &agyPromptCall{sent: make(chan struct{}), done: make(chan struct{})}
		go func() {
			params := map[string]interface{}{"sessionId": id, "prompt": blocks}
			call.err = client.RequestWithSent(promptCtx, "session/prompt", params, &call.result, call.sent)
			close(call.done)
		}()
		return call
	}
	active := start(prompt)
	select {
	case <-active.sent:
	case <-active.done:
		return active.result, active.err
	case <-ctx.Done():
		cancelAgyPrompt(client, id, active, nil)
		return agyPromptResult{}, ctx.Err()
	}

	type steerRequest struct {
		content string
		written chan error
	}
	steering := make(chan steerRequest)
	stopped := make(chan struct{})
	defer close(stopped)
	if register != nil {
		register(func(content string) error {
			if strings.TrimSpace(content) == "" {
				return fmt.Errorf("Antigravity interjection is empty")
			}
			request := steerRequest{content: content, written: make(chan error, 1)}
			select {
			case <-stopped:
				return fmt.Errorf("Antigravity turn has finished")
			case <-ctx.Done():
				return ctx.Err()
			case steering <- request:
			}
			// The owner of the active prompt reports whether the replacement
			// was written. After handoff, the caller must never resend an
			// ambiguous delivery.
			return <-request.written
		})
	}

	for {
		select {
		case <-ctx.Done():
			cancelAgyPrompt(client, id, active, nil)
			return agyPromptResult{}, ctx.Err()
		case <-active.done:
			return active.result, active.err
		case request := <-steering:
			select {
			case <-active.done:
				request.written <- fmt.Errorf("Antigravity turn has finished")
				return active.result, active.err
			default:
			}
			// agy steers by superseding the active session/prompt RPC with
			// another prompt. The replacement owns the terminal response.
			next := start([]interface{}{map[string]string{"type": "text", "text": marker + request.content}})
			select {
			case <-next.sent:
				active = next
				request.written <- nil
			case <-next.done:
				select {
				case <-next.sent:
					active = next
					request.written <- nil
				default:
					request.written <- fmt.Errorf("%w: %v", agent.ErrInterjectOutcomeUnknown, next.err)
				}
			case <-ctx.Done():
				request.written <- fmt.Errorf("%w: %v", agent.ErrInterjectOutcomeUnknown, ctx.Err())
				cancelAgyPrompt(client, id, next, active)
				return agyPromptResult{}, ctx.Err()
			}
		}
	}
}

func cancelAgyPrompt(client *acp.Client, id string, call, previous *agyPromptCall) {
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	select {
	case <-call.sent:
	case <-call.done:
		if previous == nil {
			return
		}
		call = previous
	case <-deadline.C:
		_ = client.Close()
		return
	}
	_ = client.Notify("session/cancel", map[string]string{"sessionId": id})
	select {
	case <-call.done:
	case <-deadline.C:
	}
}
