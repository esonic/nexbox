package sessionlog

import (
	"bufio"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/store"
)

// Candidate is a session file known only from a directory listing.
type Candidate struct {
	Path    string
	ID      string
	ModTime time.Time
	Size    int64
}

// PageCandidates walks candidates newest-first and opens each only until the
// page is full. probe returns ok=false for files that are not importable
// conversations (helper calls, other projects, empty).
func PageCandidates(cands []Candidate, opts agent.ListOptions, probe func(c Candidate) (title string, ok bool)) ([]agent.ImportableSession, bool) {
	sort.Slice(cands, func(i, j int) bool { return cands[i].ModTime.After(cands[j].ModTime) })
	var out []agent.ImportableSession
	for _, c := range cands {
		if !opts.Before.IsZero() && !c.ModTime.Before(opts.Before) {
			continue
		}
		if opts.Skip != nil && opts.Skip(c.ID) {
			continue
		}
		title, ok := probe(c)
		if !ok {
			continue
		}
		out = append(out, agent.ImportableSession{ID: c.ID, Title: title, UpdatedAt: c.ModTime, Size: c.Size})
		if opts.Limit > 0 && len(out) > opts.Limit {
			return out[:opts.Limit], true
		}
	}
	return out, false
}

// userMessageMarker separates NexBox's injected context header from the
// user's own text in prompts NexBox sent to the CLI.
const userMessageMarker = "[User Message]\n"

// StripPlatformContext returns the user's own text from a prompt NexBox wrapped
// with platform/project context. Prompts typed directly into a CLI have no
// marker and are returned unchanged.
func StripPlatformContext(text string) string {
	if i := strings.Index(text, userMessageMarker); i >= 0 &&
		(strings.HasPrefix(text, "[Platform Context]") || strings.HasPrefix(text, "[NexBox Platform Context]") || strings.HasPrefix(text, "[BeeHub Platform Context]") || strings.HasPrefix(text, "[Project:") || i == 0) {
		return strings.TrimSpace(text[i+len(userMessageMarker):])
	}
	return text
}

// IsPlatformUtilityPrompt reports whether the raw first prompt is one of NexBox's
// own one-shot helper calls (title / commit-message generation). Those begin
// with the bare marker and no project header, and are never real chats.
func IsPlatformUtilityPrompt(raw string) bool {
	return strings.HasPrefix(raw, userMessageMarker)
}

func ListingTitle(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(t) > 80 {
		t = string([]rune(t)[:80])
	}
	return t
}

// ForEachJSONLine streams a JSONL file, calling fn for each non-empty line.
// Lines may be arbitrarily long (tool outputs, encrypted reasoning blobs), so
// this avoids bufio.Scanner's token limit. fn returns false to stop early.
func ForEachJSONLine(path string, fn func(line []byte) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if trimmed := strings.TrimSpace(string(line)); trimmed != "" {
				if !fn(line) {
					return nil
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func ParseTimestamp(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// Turn accumulates one assistant message while a log is replayed.
type Turn struct {
	parts      []store.MessagePart
	Metadata   store.MessageMetadata
	start, end time.Time
}

func (t *Turn) Empty() bool { return len(t.parts) == 0 }

func (t *Turn) AppendText(text string) {
	if text == "" {
		return
	}
	if n := len(t.parts); n > 0 && t.parts[n-1].Type == "text" {
		t.parts[n-1].Content += text
		return
	}
	t.parts = append(t.parts, store.MessagePart{Type: "text", Content: text})
}

func (t *Turn) AppendThinking(text string) {
	if text == "" {
		return
	}
	if n := len(t.parts); n > 0 && t.parts[n-1].Type == "thinking" {
		t.parts[n-1].Content += text
		return
	}
	t.parts = append(t.parts, store.MessagePart{Type: "thinking", Content: text})
}

func (t *Turn) AddToolUse(id, name, input, parent string) {
	t.Metadata.ToolCalls++
	t.parts = append(t.parts, store.MessagePart{
		Type:         "tool_use",
		ToolCallID:   id,
		ToolName:     name,
		Input:        input,
		ParentToolID: parent,
		State:        "complete",
	})
}

func (t *Turn) AddToolResult(id, output, diff string, isError bool) {
	if isError {
		for i := range t.parts {
			if t.parts[i].Type == "tool_use" && t.parts[i].ToolCallID == id {
				t.parts[i].State = "error"
			}
		}
	}
	t.parts = append(t.parts, store.MessagePart{
		Type:       "tool_result",
		ToolCallID: id,
		Output:     output,
		Diff:       diff,
		IsError:    isError,
	})
}

func (t *Turn) Touch(ts time.Time) {
	if ts.IsZero() {
		return
	}
	if t.start.IsZero() {
		t.start = ts
	}
	t.end = ts
}

// FlushTurn appends the accumulated assistant message (if any) to out.
func FlushTurn(out *[]agent.ImportedMessage, t *Turn) {
	if t.Empty() {
		*t = Turn{}
		return
	}
	if !t.start.IsZero() && !t.end.IsZero() {
		t.Metadata.DurationMs = t.end.Sub(t.start).Milliseconds()
	}
	*out = append(*out, agent.ImportedMessage{
		Role:      "assistant",
		Parts:     t.parts,
		Metadata:  t.Metadata,
		CreatedAt: t.start,
	})
	*t = Turn{}
}
