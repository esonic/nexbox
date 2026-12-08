package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/claude"
	"github.com/esonic/nexbox/agent/codex"
	"github.com/esonic/nexbox/agent/cursor"
	"github.com/esonic/nexbox/agent/zeroclaw"
	"github.com/esonic/nexbox/config"
	"github.com/esonic/nexbox/store"
)

type modelCatalogTestAgent struct{}

type latestForkTestAgent struct {
	fork func(string, agent.ForkContext, string) (string, error)
}

func (a latestForkTestAgent) Capabilities() agent.Capabilities {
	return agent.Capabilities{Fork: true, ForkLatestOnly: true}
}

func (a latestForkTestAgent) SendMessage(context.Context, agent.Request, agent.EventCallback) (agent.Result, error) {
	return agent.Result{}, nil
}

func (a latestForkTestAgent) ForkLatest(_ context.Context, dir string, source agent.ForkContext, reply string) (string, error) {
	return a.fork(dir, source, reply)
}

func (modelCatalogTestAgent) Capabilities() agent.Capabilities { return agent.Capabilities{} }
func (modelCatalogTestAgent) SendMessage(context.Context, agent.Request, agent.EventCallback) (agent.Result, error) {
	return agent.Result{}, nil
}
func (modelCatalogTestAgent) ListSupportedModels(context.Context) ([]agent.ModelInfo, string) {
	return []agent.ModelInfo{{ID: "openrouter/minimax/minimax-m3:free", Label: "MiniMax M3 Free"}}, "dynamic"
}

// newAgentGateServer builds a Server whose ResolveAgent falls back to "claude",
// mirroring a stock local install. A real config.Manager is wired in because
// other Server helpers dereference s.Config.
func newAgentGateServer(t *testing.T) *Server {
	t.Helper()
	db, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	st := store.NewSQLiteStore(db)
	// nexbox is multi-user: doRequest attaches an auth cookie for the seeded
	// "tester" user, so the gate tests need an Authenticator and that user.
	if _, err := st.CreateUser("tester", "ignored"); err != nil {
		t.Fatalf("create test user: %v", err)
	}
	cfg, err := config.NewManager(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatalf("config.NewManager: %v", err)
	}
	claude := claude.NewClaudeAgent()
	codex := codex.NewCodexAgent()
	cursor := cursor.NewCursorAgent()
	return &Server{
		Store:  st,
		Auth:   NewAuthenticator(),
		Hub:    NewChatHub(),
		Config: cfg,
		Agent:  claude,
		Agents: map[string]agent.Agent{
			"claude": claude,
			"codex":  codex,
			"cursor": cursor,
		},
		AgentName: "claude",
		DataDir:   t.TempDir(),
	}
}

func TestForkSession_UsesMessageIDAndOpaqueCheckpoint(t *testing.T) {
	s := newAgentGateServer(t)
	parent, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "codex", Agent: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if err := s.Store.UpdateSessionAgentID(parent.ID, "thread-parent"); err != nil {
		t.Fatalf("UpdateSessionAgentID: %v", err)
	}
	message, err := s.Store.CreateMessage(parent.ID, "assistant",
		[]store.MessagePart{{Type: "text", Content: "done"}},
		store.MessageMetadata{AgentCheckpoint: "opaque-turn-2"})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	rr := doRequest(t, s, http.MethodPost, "/api/sessions/"+parent.ID+"/fork", map[string]string{
		"message_id": message.ID,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var forked store.Session
	if err := json.NewDecoder(rr.Body).Decode(&forked); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if forked.ForkedFromMessageID != message.ID || forked.ForkedAtAgentCheckpoint != "opaque-turn-2" {
		t.Fatalf("unexpected fork lineage: %+v", forked)
	}
}

func TestForkSession_LatestOnlyTakesNativeSnapshot(t *testing.T) {
	s := newAgentGateServer(t)
	s.SessionManager = agent.NewSessionManager()
	parent, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "source", Agent: "latest"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.UpdateSessionAgentID(parent.ID, "native-parent"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := s.Store.UpdateSessionWorktree(parent.ID, "worktree", dir); err != nil {
		t.Fatal(err)
	}
	add := func(role, text string, meta store.MessageMetadata) string {
		t.Helper()
		msg, err := s.Store.CreateMessage(parent.ID, role, []store.MessagePart{{Type: "text", Content: text}}, meta)
		if err != nil {
			t.Fatal(err)
		}
		return msg.ID
	}
	old := add("assistant", "older", store.MessageMetadata{AgentCheckpoint: "old"})
	latest := add("assistant", "latest reply", store.MessageMetadata{AgentCheckpoint: "checkpoint"})
	add("user", "a late interjection in the same turn", store.MessageMetadata{Interjected: true})
	calls := 0
	s.Agents["latest"] = latestForkTestAgent{fork: func(workDir string, source agent.ForkContext, reply string) (string, error) {
		calls++
		if !s.SessionManager.IsActive(parent.ID) || workDir != dir || source.SessionID != "native-parent" ||
			source.Checkpoint != "checkpoint" || reply != "latest reply" {
			t.Errorf("native fork inputs: %q, %+v, %q", workDir, source, reply)
		}
		return "native-child", nil
	}}
	post := func(id string) *httptest.ResponseRecorder {
		return doRequest(t, s, http.MethodPost, "/api/sessions/"+parent.ID+"/fork", map[string]string{"message_id": id})
	}
	if rr := post(old); rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "earlier messages") {
		t.Fatalf("earlier reply: %d %s", rr.Code, rr.Body)
	}
	s.SessionManager.SetActive(parent.ID, true)
	if rr := post(latest); rr.Code != http.StatusConflict {
		t.Fatalf("busy parent: %d %s", rr.Code, rr.Body)
	}
	s.SessionManager.SetActive(parent.ID, false)
	rr := post(latest)
	if rr.Code != http.StatusCreated || calls != 1 {
		t.Fatalf("latest reply: %d %s, native calls=%d", rr.Code, rr.Body, calls)
	}
	var child store.Session
	if err := json.NewDecoder(rr.Body).Decode(&child); err != nil {
		t.Fatal(err)
	}
	persisted, err := s.Store.GetSession(child.ID)
	if err != nil || persisted == nil || persisted.AgentSessionID != "native-child" || persisted.ForkedFromMessageID != latest {
		t.Fatalf("persisted child: %+v, err=%v", persisted, err)
	}
	messages, err := s.Store.ListMessages(child.ID)
	if err != nil || len(messages) != 3 || !messages[2].Metadata.Interjected {
		t.Fatalf("copied transcript: %+v, err=%v", messages, err)
	}
}

func TestForkSession_RequiresCheckpoint(t *testing.T) {
	s := newAgentGateServer(t)
	parent, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "codex", Agent: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	message, err := s.Store.CreateMessage(parent.ID, "assistant",
		[]store.MessagePart{{Type: "text", Content: "done"}}, store.MessageMetadata{})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	rr := doRequest(t, s, http.MethodPost, "/api/sessions/"+parent.ID+"/fork", map[string]string{"message_id": message.ID})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rr.Code, rr.Body.String())
	}
}

func TestForkSession_UsesCapabilityInsteadOfAgentName(t *testing.T) {
	s := newAgentGateServer(t)
	s.Agents["future-agent"] = codex.NewCodexAgent()
	parent, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "future", Agent: "future-agent"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	message, _ := s.Store.CreateMessage(parent.ID, "assistant",
		[]store.MessagePart{{Type: "text", Content: "done"}},
		store.MessageMetadata{AgentCheckpoint: "opaque"})
	rr := doRequest(t, s, http.MethodPost, "/api/sessions/"+parent.ID+"/fork", map[string]string{"message_id": message.ID})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", rr.Code, rr.Body.String())
	}
}

func TestForkSession_RejectsAgentWithoutForkCapability(t *testing.T) {
	s := newAgentGateServer(t)
	parent, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "cursor", Agent: "cursor"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	message, _ := s.Store.CreateMessage(parent.ID, "assistant",
		[]store.MessagePart{{Type: "text", Content: "done"}},
		store.MessageMetadata{AgentCheckpoint: "opaque"})
	rr := doRequest(t, s, http.MethodPost, "/api/sessions/"+parent.ID+"/fork", map[string]string{"message_id": message.ID})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rr.Code, rr.Body.String())
	}
}

func TestListAvailableAgents_IncludesCapabilities(t *testing.T) {
	s := newAgentGateServer(t)
	rr := doRequest(t, s, http.MethodGet, "/api/available-agents", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		Capabilities map[string]agent.Capabilities `json:"capabilities"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !body.Capabilities["codex"].Fork || !body.Capabilities["codex"].Interject {
		t.Fatalf("codex capabilities = %+v", body.Capabilities["codex"])
	}
	if body.Capabilities["cursor"].Fork || body.Capabilities["cursor"].Interject {
		t.Fatalf("cursor capabilities = %+v", body.Capabilities["cursor"])
	}
}

func TestListAvailableModels_UsesAgentCatalog(t *testing.T) {
	s := newAgentGateServer(t)
	s.Agents["crush"] = modelCatalogTestAgent{}

	rr := doRequest(t, s, http.MethodGet, "/api/available-models?agent=crush", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		Agent  string            `json:"agent"`
		Models []string          `json:"models"`
		Info   []agent.ModelInfo `json:"models_info"`
		Source string            `json:"source"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Agent != "crush" || body.Source != "dynamic" || len(body.Models) != 1 || body.Models[0] != "openrouter/minimax/minimax-m3:free" {
		t.Fatalf("unexpected models response: %#v", body)
	}
	if len(body.Info) != 1 || body.Info[0].Label != "MiniMax M3 Free" {
		t.Fatalf("unexpected model info: %#v", body.Info)
	}
}

func TestUpdateSessionRejectsModelChangeForStartedNewSessionOnlyAgent(t *testing.T) {
	s := newAgentGateServer(t)
	s.Agents["zeroclaw"] = zeroclaw.NewZeroClawAgent()
	model := "coder"
	sess, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "zero", Agent: "zeroclaw", Model: model})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := s.Store.CreateMessage(sess.ID, "user", []store.MessagePart{{Type: "text", Content: "hello"}}, store.MessageMetadata{}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	rr := doRequest(t, s, http.MethodPut, "/api/sessions/"+sess.ID, map[string]string{"model": "other"})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	stored, err := s.Store.GetSession(sess.ID)
	if err != nil || stored.Model != model {
		t.Fatalf("stored model = %q, err=%v", stored.Model, err)
	}
}

func TestUpdateSessionAllowsModelChangeForFreshNewSessionOnlyAgent(t *testing.T) {
	s := newAgentGateServer(t)
	s.Agents["zeroclaw"] = zeroclaw.NewZeroClawAgent()
	sess, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "zero", Agent: "zeroclaw", Model: "coder"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	rr := doRequest(t, s, http.MethodPut, "/api/sessions/"+sess.ID, map[string]string{"model": "other"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
}

// TestPersistSessionAgent_StampsEmptyAgent guards the whole-session fork-button
// regression: a session created without an agent (as scratch sessions are) must
// get the resolved agent written to its row the first time it is used, so the
// frontend can resolve the selected agent's capabilities. This is the
// source-of-truth fix; there is deliberately no read-time fallback for legacy rows.
func TestPersistSessionAgent_StampsEmptyAgent(t *testing.T) {
	s := newAgentGateServer(t)

	sess, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "scratch"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if sess.Agent != "" {
		t.Fatalf("precondition: expected empty agent, got %q", sess.Agent)
	}

	s.persistSessionAgent(sess)

	if sess.Agent != "claude" {
		t.Errorf("in-memory session.Agent = %q, want %q", sess.Agent, "claude")
	}
	got, err := s.Store.GetSession(sess.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Agent != "claude" {
		t.Errorf("persisted agent = %q, want %q (fork button stays hidden otherwise)", got.Agent, "claude")
	}
}

// TestPersistSessionAgent_LeavesExistingAgent verifies the helper never
// clobbers an agent the user actually chose.
func TestPersistSessionAgent_LeavesExistingAgent(t *testing.T) {
	s := newAgentGateServer(t)

	sess, err := s.Store.CreateSession(store.CreateSessionRequest{Name: "chosen", Agent: "codex"})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	s.persistSessionAgent(sess)

	if sess.Agent != "codex" {
		t.Errorf("session.Agent = %q, want %q (must not overwrite a chosen agent)", sess.Agent, "codex")
	}
}
