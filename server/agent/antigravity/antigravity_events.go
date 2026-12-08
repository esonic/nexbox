package antigravity

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/acp"
	"github.com/esonic/nexbox/agent/internal/adapterutil"
	"github.com/esonic/nexbox/agent/internal/diffutil"
	"github.com/google/uuid"
)

type agyTurn struct {
	cb      agent.EventCallback
	session atomic.Pointer[string]
	model   string // set before publishing session
	tools   map[string]*agyTool
}

type agyTool struct {
	name     string
	input    string
	output   string
	diffs    map[string][]string
	finished bool
}

type agyToolContent struct {
	Type    string          `json:"type"`
	Content json.RawMessage `json:"content"`
	Path    string          `json:"path"`
	OldText *string         `json:"oldText"`
	NewText string          `json:"newText"`
}

type agyToolUpdate struct {
	ID        string           `json:"toolCallId"`
	Title     string           `json:"title"`
	Kind      string           `json:"kind"`
	Status    string           `json:"status"`
	RawInput  json.RawMessage  `json:"rawInput"`
	RawOutput json.RawMessage  `json:"rawOutput"`
	Content   []agyToolContent `json:"content"`
}

func (t *agyTurn) handleUpdate(params json.RawMessage) {
	active := t.session.Load()
	if active == nil {
		return // session/load replays historical updates before session/prompt
	}
	var frame struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Type    string          `json:"sessionUpdate"`
			Content json.RawMessage `json:"content"`
			Used    int             `json:"used"`
			Size    int             `json:"size"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &frame) != nil || frame.SessionID != *active {
		return
	}

	update := frame.Update
	switch update.Type {
	case "agent_message_chunk", "agent_thought_chunk":
		if text := acp.ContentText(update.Content); text != "" {
			event := agent.StreamEvent{Type: agent.EventTextDelta, Content: text}
			if update.Type == "agent_thought_chunk" {
				event.Type, event.ToolName = agent.EventThinking, "Thinking"
			}
			t.cb(event)
		}
	case "tool_call", "tool_call_update":
		var toolFrame struct {
			Update agyToolUpdate `json:"update"`
		}
		if json.Unmarshal(params, &toolFrame) == nil {
			t.updateTool(toolFrame.Update)
		}
	case "usage_update":
		t.cb(agent.StreamEvent{Type: agent.EventContextUsage, Metadata: map[string]interface{}{
			"model": t.model, "usedTokens": update.Used, "contextWindow": update.Size,
		}})
	}
}

// ACP tool updates can omit fields sent in a previous notification. Retain
// input, output and per-file diffs until the tool reaches a terminal status.
func (t *agyTurn) updateTool(update agyToolUpdate) {
	if update.ID == "" {
		return
	}
	input := acp.RenderRawValue(update.RawInput)
	tool := t.tools[update.ID]
	if tool == nil {
		tool = &agyTool{name: adapterutil.FirstNonEmpty(update.Title, update.Kind, "tool"), input: input}
		t.tools[update.ID] = tool
		t.cb(agent.StreamEvent{Type: agent.EventToolStart, ToolID: update.ID, ToolName: tool.name, Input: input})
	}
	if tool.finished {
		return
	}
	if input != "" && input != tool.input {
		tool.input = input
		t.cb(agent.StreamEvent{Type: agent.EventToolInputReplace, ToolID: update.ID, Input: input})
	}
	var texts []string
	for _, content := range update.Content {
		switch content.Type {
		case "content":
			if text := acp.ContentText(content.Content); text != "" {
				texts = append(texts, text)
			}
		case "diff":
			if content.Path == "" {
				continue
			}
			before := ""
			if content.OldText != nil {
				before = *content.OldText
			}
			if diff := diffutil.UnifiedDiffFromTexts(content.Path, before, content.NewText); diff != "" && !slices.Contains(tool.diffs[content.Path], diff) {
				if tool.diffs == nil {
					tool.diffs = make(map[string][]string)
				}
				tool.diffs[content.Path] = append(tool.diffs[content.Path], diff)
			}
		}
	}
	if output := adapterutil.FirstNonEmpty(strings.Join(texts, "\n"), acp.RenderRawValue(update.RawOutput)); output != "" {
		tool.output = output
	}
	switch update.Status {
	case "completed", "failed":
		tool.finished = true
		var diff strings.Builder
		if update.Status == "completed" {
			paths := make([]string, 0, len(tool.diffs))
			for path := range tool.diffs {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			for _, path := range paths {
				if len(paths) > 1 {
					diff.WriteString("diff --git " + strconv.Quote("a/"+path) + " " + strconv.Quote("b/"+path) + "\n")
				}
				sections := tool.diffs[path]
				diff.WriteString(sections[0])
				for _, section := range sections[1:] {
					if i := strings.Index(section, "\n@@ "); i >= 0 {
						diff.WriteString(section[i+1:])
					}
				}
			}
		}
		t.cb(agent.StreamEvent{
			Type: agent.EventToolResult, ToolID: update.ID, ToolName: tool.name,
			Output: tool.output, Diff: diff.String(), IsError: update.Status == "failed",
		})
	}
}

type agyQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type agyQuestion struct {
	Key         string              `json:"question"`
	Prompt      string              `json:"header"`
	MultiSelect bool                `json:"multiSelect,omitempty"`
	AllowOther  bool                `json:"allowOther"`
	Options     []agyQuestionOption `json:"options,omitempty"`
}

func askAgy(ctx context.Context, handler agent.UserInputHandler, requestID, tool, title string, questions []agyQuestion) (map[string][]string, bool) {
	if handler == nil || ctx.Err() != nil {
		return nil, false
	}
	input, _ := json.Marshal(map[string]interface{}{"question": title, "questions": questions})
	if requestID == "" {
		requestID = uuid.NewString()
	}
	response, err := handler(requestID, tool, string(input))
	if err != nil || ctx.Err() != nil {
		return nil, false
	}
	var answer struct {
		Answers    map[string]string   `json:"answers"`
		Selections map[string][]string `json:"selections"`
	}
	if json.Unmarshal([]byte(response), &answer) != nil {
		return map[string][]string{questions[0].Key: {strings.TrimSpace(response)}}, true
	}
	if answer.Selections != nil {
		return answer.Selections, true
	}
	selections := make(map[string][]string, len(answer.Answers))
	for _, question := range questions {
		if value, ok := answer.Answers[question.Key]; ok {
			if question.MultiSelect {
				selections[question.Key] = strings.Split(value, ", ")
			} else {
				selections[question.Key] = []string{value}
			}
		}
	}
	return selections, true
}

func (t *agyTurn) handleRequest(ctx context.Context, handler agent.UserInputHandler, method string, params json.RawMessage) (interface{}, *acp.WireError) {
	switch method {
	case "session/request_permission":
		return t.permission(ctx, handler, params), nil
	case "elicitation/create":
		return t.elicit(ctx, handler, params), nil
	default:
		return nil, &acp.WireError{Code: -32601, Message: "method not supported by Nexbox ACP client"}
	}
}

func (t *agyTurn) permission(ctx context.Context, handler agent.UserInputHandler, params json.RawMessage) interface{} {
	cancelled := map[string]interface{}{"outcome": map[string]string{"outcome": "cancelled"}}
	var permission struct {
		SessionID string        `json:"sessionId"`
		Tool      agyToolUpdate `json:"toolCall"`
		Options   []struct {
			ID   string `json:"optionId"`
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	active := t.session.Load()
	if active == nil || json.Unmarshal(params, &permission) != nil || permission.SessionID != *active {
		return cancelled
	}
	t.updateTool(permission.Tool)
	title := adapterutil.FirstNonEmpty(permission.Tool.Title, permission.Tool.Kind, "Antigravity tool permission")
	question := agyQuestion{Key: title, Prompt: title}
	// Option text is returned by the shared question UI. If labels collide,
	// show the distinct IDs so an approval and rejection remain unambiguous.
	labelCounts := make(map[string]int)
	for _, option := range permission.Options {
		labelCounts[adapterutil.FirstNonEmpty(option.Name, option.ID)]++
	}
	ids := make(map[string]string)
	for _, option := range permission.Options {
		if option.ID == "" {
			continue
		}
		label := adapterutil.FirstNonEmpty(option.Name, option.ID)
		if labelCounts[label] > 1 {
			label += " (" + option.ID + ")"
		}
		if _, exists := ids[label]; exists {
			return cancelled
		}
		question.Options = append(question.Options, agyQuestionOption{Label: label, Description: strings.ReplaceAll(option.Kind, "_", " ")})
		ids[label] = option.ID
	}
	if len(ids) == 0 {
		return cancelled
	}
	selections, answered := askAgy(ctx, handler, permission.Tool.ID, "AntigravityPermission", "Antigravity permission", []agyQuestion{question})
	if answer := selections[question.Key]; answered && len(answer) == 1 {
		if id, exists := ids[answer[0]]; exists {
			return map[string]interface{}{"outcome": map[string]string{"outcome": "selected", "optionId": id}}
		}
	}
	return cancelled
}

type agyFormProperty struct {
	Type        string           `json:"type"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Enum        []string         `json:"enum"`
	EnumNames   []string         `json:"enumNames"`
	OneOf       []agyEnumChoice  `json:"oneOf"`
	AnyOf       []agyEnumChoice  `json:"anyOf"`
	Items       *agyFormProperty `json:"items"`
}

type agyEnumChoice struct {
	Value       *string `json:"const"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
}

func (p agyFormProperty) choices() ([]agyQuestionOption, map[string]string, bool) {
	var options []agyQuestionOption
	values := make(map[string]string)
	choices := append(append([]agyEnumChoice{}, p.OneOf...), p.AnyOf...)
	for i := range p.Enum {
		choice := agyEnumChoice{Value: &p.Enum[i]}
		if i < len(p.EnumNames) {
			choice.Title = p.EnumNames[i]
		}
		choices = append(choices, choice)
	}
	if p.Type == "boolean" {
		yes, no := "true", "false"
		choices = []agyEnumChoice{{Value: &yes, Title: "Yes"}, {Value: &no, Title: "No"}}
	}
	open := len(choices) == 0
	for _, choice := range choices {
		if choice.Value == nil {
			open = true // a string alternative alongside enum constants
			continue
		}
		label := adapterutil.FirstNonEmpty(choice.Title, *choice.Value, "(empty)")
		if _, exists := values[label]; exists {
			label = *choice.Value
		}
		if _, exists := values[label]; exists {
			continue
		}
		options = append(options, agyQuestionOption{Label: label, Description: choice.Description})
		values[label] = *choice.Value
	}
	return options, values, open
}

func (t *agyTurn) elicit(ctx context.Context, handler agent.UserInputHandler, params json.RawMessage) interface{} {
	cancelled := map[string]string{"action": "cancel"}
	var request struct {
		SessionID string `json:"sessionId"`
		ToolID    string `json:"toolCallId"`
		Mode      string `json:"mode"`
		Message   string `json:"message"`
		Schema    struct {
			Properties map[string]agyFormProperty `json:"properties"`
			Required   []string                   `json:"required"`
		} `json:"requestedSchema"`
	}
	active := t.session.Load()
	if active == nil || json.Unmarshal(params, &request) != nil ||
		request.SessionID != *active || request.Mode != "form" || len(request.Schema.Properties) == 0 {
		return cancelled
	}
	keys := make([]string, 0, len(request.Schema.Properties))
	for key := range request.Schema.Properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	required := make(map[string]bool)
	for _, key := range request.Schema.Required {
		required[key] = true
	}
	questions := make([]agyQuestion, 0, len(keys))
	answerValues := make(map[string]map[string]string)
	blankLabels := make(map[string]string)
	for _, key := range keys {
		property := request.Schema.Properties[key]
		question := agyQuestion{Key: key, Prompt: adapterutil.FirstNonEmpty(property.Description, property.Title, key)}
		switch property.Type {
		case "array":
			if property.Items == nil || property.Items.Type != "string" && property.Items.Type != "" {
				return cancelled
			}
			question.MultiSelect = true
			property = *property.Items
		case "string", "integer", "number", "boolean", "":
		default:
			return cancelled
		}
		options, values, open := property.choices()
		question.Options, question.AllowOther = options, open
		if !required[key] {
			label := "Leave blank"
			for {
				if _, exists := values[label]; !exists {
					break
				}
				label += "…"
			}
			question.Options = append(question.Options, agyQuestionOption{Label: label})
			blankLabels[key] = label
		}
		answerValues[key] = values
		questions = append(questions, question)
	}
	answers, ok := askAgy(ctx, handler, request.ToolID, "AskUserQuestion", adapterutil.FirstNonEmpty(request.Message, "Antigravity question"), questions)
	if !ok {
		return cancelled
	}
	content := make(map[string]interface{})
	for _, question := range questions {
		key := question.Key
		var values []string
		for _, label := range answers[key] {
			if blank, exists := blankLabels[key]; !exists || label != blank {
				if value, offered := answerValues[key][label]; offered {
					values = append(values, value)
				} else if question.AllowOther {
					values = append(values, label)
				} else {
					return cancelled
				}
			}
		}
		if len(values) == 0 && !required[key] {
			continue
		}
		if question.MultiSelect && len(values) > 0 {
			content[key] = values
			continue
		}
		if len(values) != 1 {
			return cancelled
		}
		value := values[0]
		switch request.Schema.Properties[key].Type {
		case "integer":
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return cancelled
			}
			content[key] = n
		case "number":
			if !json.Valid([]byte(value)) {
				return cancelled
			}
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				return cancelled
			}
			content[key] = n
		case "boolean":
			content[key] = value == "true"
		default:
			content[key] = value
		}
	}
	return map[string]interface{}{"action": "accept", "content": content}
}
