package testutil

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/esonic/nexbox/agent"
)

// MCPServer serves a minimal streamable HTTP MCP server with one
// tool, and reports the X-Test header seen on tools/call.
func MCPServer(t *testing.T) (string, func() string) {
	var mu sync.Mutex
	header := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if len(request.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result interface{}
		switch request.Method {
		case "initialize":
			result = map[string]interface{}{"protocolVersion": "2025-03-26", "capabilities": map[string]interface{}{"tools": map[string]interface{}{}}, "serverInfo": map[string]interface{}{"name": "nexbox_test", "version": "1"}}
		case "tools/list":
			result = map[string]interface{}{"tools": []interface{}{map[string]interface{}{"name": "magic_number", "description": "Returns the magic number.", "inputSchema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}}}}
		case "tools/call":
			mu.Lock()
			header = r.Header.Get("X-Test")
			mu.Unlock()
			result = map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": "4817"}}}
		default:
			result = map[string]interface{}{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}))
	t.Cleanup(server.Close)
	return server.URL + "/mcp", func() string {
		mu.Lock()
		defer mu.Unlock()
		return header
	}
}

type Recorder struct {
	mu     sync.Mutex
	events []agent.StreamEvent
}

func (r *Recorder) Callback(event agent.StreamEvent) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *Recorder) Text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var sb strings.Builder
	for _, event := range r.events {
		if event.Type == agent.EventTextDelta {
			sb.WriteString(event.Content)
		}
	}
	return sb.String()
}

func (r *Recorder) Find(kind string, match func(agent.StreamEvent) bool) *agent.StreamEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.events {
		if r.events[i].Type == kind && (match == nil || match(r.events[i])) {
			return &r.events[i]
		}
	}
	return nil
}

func (r *Recorder) Events() []agent.StreamEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agent.StreamEvent(nil), r.events...)
}
