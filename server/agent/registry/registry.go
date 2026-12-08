// Package registry wires Nexbox's built-in agent adapters into the server.
package registry

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/antigravity"
	"github.com/esonic/nexbox/agent/claude"
	"github.com/esonic/nexbox/agent/codex"
	"github.com/esonic/nexbox/agent/crush"
	"github.com/esonic/nexbox/agent/kimi"
	"github.com/esonic/nexbox/agent/pi"
	"github.com/esonic/nexbox/agent/zeroclaw"
)

type Options struct {
	DataDir      string
	MCPServerURL string
	MCPToolNames []string
}

type registration struct {
	id    string
	label string
	// The executable is empty for agents that are always registered.
	create func(Options) (backend agent.Agent, executable string)
}

// The list order is also the display order for available backends.
var builtins = []registration{
	{"claude", "Claude Code", func(opts Options) (agent.Agent, string) {
		a := claude.NewClaudeAgent()
		a.MCPServerURL, a.MCPToolNames, a.DataDir = opts.MCPServerURL, opts.MCPToolNames, opts.DataDir
		return a, ""
	}},
	{"codex", "Codex", func(opts Options) (agent.Agent, string) {
		a := codex.NewCodexAgent()
		a.MCPServerURL = opts.MCPServerURL
		return a, ""
	}},
	{"pi", "Pi", func(opts Options) (agent.Agent, string) {
		a := pi.NewPiAgent()
		a.MCPServerURL = opts.MCPServerURL
		return a, ""
	}},
	{"crush", "Crush", func(opts Options) (agent.Agent, string) {
		a := crush.NewCrushAgent()
		a.DataDir = filepath.Join(opts.DataDir, "crush")
		return a, a.CLIPath
	}},
	{"zeroclaw", "ZeroClaw", func(Options) (agent.Agent, string) {
		a := zeroclaw.NewZeroClawAgent()
		return a, a.CLIPath
	}},
	{"kimi", "Kimi", func(opts Options) (agent.Agent, string) {
		a := kimi.NewKimiAgent()
		a.MCPServerURL = opts.MCPServerURL
		return a, a.CLIPath
	}},
	{"agy", "Antigravity", func(opts Options) (agent.Agent, string) {
		a := antigravity.NewAntigravityAgent()
		a.MCPServerURL = opts.MCPServerURL
		return a, a.CLIPath
	}},
}

type Registry struct {
	Agents map[string]agent.Agent
	Order  []string
}

func Open(opts Options) *Registry {
	r := &Registry{Agents: make(map[string]agent.Agent, len(builtins))}
	for _, item := range builtins {
		backend, path := item.create(opts)
		if path != "" && !cliAvailable(path) {
			log.Printf("  %s CLI %q not found; skipping agent", item.label, path)
			continue
		}
		r.Agents[item.id] = backend
		r.Order = append(r.Order, item.id)
		if warmup, ok := backend.(interface{ WarmupSupportedModels(context.Context) }); ok {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				warmup.WarmupSupportedModels(ctx)
			}()
		}
	}
	return r
}

func (r *Registry) Close() {
	for i := len(r.Order) - 1; i >= 0; i-- {
		if backend, ok := r.Agents[r.Order[i]].(interface{ Close() }); ok {
			backend.Close()
		}
	}
}

func cliAvailable(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	if strings.ContainsRune(path, os.PathSeparator) {
		info, err := os.Stat(path)
		return err == nil && !info.IsDir()
	}
	_, err := exec.LookPath(path)
	return err == nil
}
