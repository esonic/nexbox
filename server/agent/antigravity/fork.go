package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/acp"
	"github.com/google/uuid"
)

const agyForkCheckpointPrefix = "agy-turn-v1:"

var _ agent.LatestSessionForker = (*AntigravityAgent)(nil)

func agyTurnMarker(id string) string {
	return "[Nexbox turn ID: " + id + "]\n"
}

func newAgyCheckpoint(message string) (checkpoint, marker string) {
	// agy needs the leading slash to recognize a native command.
	if agent.IsSlashCommand(message) {
		return "", ""
	}
	id := uuid.NewString()
	return agyForkCheckpointPrefix + id, agyTurnMarker(id)
}

type agyReplayMessage struct {
	user bool
	text string
}

// ForkLatest opens history through the public ACP replay interface and checks
// both the source and the fork. A second CLI client could advance the source
// during the fork, so checking only the parent would allow its newer history
// into a branch that Nexbox displays at the earlier reply.
func (a *AntigravityAgent) ForkLatest(ctx context.Context, workDir string, source agent.ForkContext, replyText string) (string, error) {
	cwd, err := filepath.Abs(workDir)
	if err != nil {
		return "", err
	}
	client := a.newClient()
	defer client.Close()
	var mu sync.Mutex
	var messages []agyReplayMessage
	var replayID string
	client.SetNotificationHandler(func(method string, raw json.RawMessage) {
		if method != "session/update" {
			return
		}
		var frame struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				Type    string          `json:"sessionUpdate"`
				Content json.RawMessage `json:"content"`
			} `json:"update"`
		}
		if json.Unmarshal(raw, &frame) != nil {
			return
		}
		switch frame.Update.Type {
		case "user_message_chunk", "agent_message_chunk":
		default:
			return
		}
		text := acp.ContentText(frame.Update.Content)
		mu.Lock()
		defer mu.Unlock()
		if frame.SessionID != replayID || replayID == "" {
			return
		}
		user := frame.Update.Type == "user_message_chunk"
		if !user && len(messages) > 0 && !messages[len(messages)-1].user {
			messages[len(messages)-1].text += text
		} else {
			messages = append(messages, agyReplayMessage{user: user, text: text})
		}
	})

	init, err := initializeAgy(ctx, client, cwd, false)
	if err != nil {
		return "", err
	}
	cap := init.Capabilities
	if cap.Session.Fork == nil || cap.Session.Close == nil || !cap.LoadSession {
		return "", fmt.Errorf("this Antigravity CLI does not support checked forks; update agy to 1.5.23 or later")
	}
	params := func(id string) map[string]interface{} {
		return map[string]interface{}{"sessionId": id, "cwd": cwd, "mcpServers": []interface{}{}}
	}
	replay := func(id string) ([]agyReplayMessage, error) {
		mu.Lock()
		replayID, messages = id, nil
		mu.Unlock()
		if err := client.Request(ctx, "session/load", params(id), nil); err != nil {
			return nil, agyRPCError(err, client)
		}
		mu.Lock()
		history := messages
		replayID = ""
		mu.Unlock()
		if err := client.Request(ctx, "session/close", map[string]string{"sessionId": id}, nil); err != nil {
			return nil, agyRPCError(err, client)
		}
		return history, nil
	}
	parent, err := replay(source.SessionID)
	if err != nil {
		return "", fmt.Errorf("read Antigravity source history: %w", err)
	}
	if !agyReplayMatchesLatest(parent, source.Checkpoint, replyText) {
		return "", agent.ErrForkSourceChanged
	}

	var forked agySession
	if err := client.Request(ctx, "session/fork", params(source.SessionID), &forked); err != nil {
		return "", agyRPCError(err, client)
	}
	if forked.ID == "" || forked.ID == source.SessionID {
		return "", fmt.Errorf("Antigravity session/fork did not return a new session ID")
	}
	// session/fork returns an active child. Close it before loading its
	// persisted history for comparison. The next turn will attach Nexbox MCP.
	if err := client.Request(ctx, "session/close", map[string]string{"sessionId": forked.ID}, nil); err != nil {
		return "", agyRPCError(err, client)
	}
	copied, err := replay(forked.ID)
	if err != nil {
		return "", fmt.Errorf("read Antigravity fork history: %w", err)
	}
	if !slices.Equal(parent, copied) {
		return "", agent.ErrForkSourceChanged
	}
	return forked.ID, nil
}

func agyReplayMatchesLatest(history []agyReplayMessage, checkpoint, replyText string) bool {
	id, marked := strings.CutPrefix(checkpoint, agyForkCheckpointPrefix)
	marker := agyTurnMarker(id)
	lastUser := -1
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].user {
			lastUser = i
			break
		}
	}
	if lastUser < 0 || (marked && (id == "" || !strings.Contains(history[lastUser].text, marker))) {
		return false
	}
	start := lastUser
	if marked {
		// A steered Nexbox turn may contain several ACP user messages with
		// the same turn ID. Include the replies they produced in this turn.
		for i := lastUser - 1; i >= 0; i-- {
			if history[i].user {
				if !strings.Contains(history[i].text, marker) {
					break
				}
				start = i
			}
		}
	}
	var text strings.Builder
	for _, entry := range history[start+1:] {
		if !entry.user {
			text.WriteString(entry.text)
		}
	}
	expected := strings.TrimSpace(replyText)
	if strings.TrimSpace(text.String()) != expected {
		return false
	}
	if marked {
		return true
	}
	// Old replies have no turn ID. Match their text only when it identifies
	// a single replayed reply, so an identical later answer cannot move the cut.
	if expected == "" {
		return false
	}
	for _, entry := range history[:lastUser] {
		if !entry.user && strings.TrimSpace(entry.text) == expected {
			return false
		}
	}
	return true
}
