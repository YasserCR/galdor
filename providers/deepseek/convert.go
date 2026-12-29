package deepseek

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// buildRequest translates a galdor provider.Request into DeepSeek's wire
// shape.
func buildRequest(req provider.Request, stream bool) (*chatRequest, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("%w: Model is required", provider.ErrInvalidRequest)
	}
	out := &chatRequest{
		Model:       req.Model,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stop:        req.StopSequences,
		Stream:      stream,
	}
	if stream {
		out.StreamOptions = &wireStreamOpts{IncludeUsage: true}
	}

	// DeepSeek thinks unless told not to; galdor reasons only when the
	// request asks. Effort goes as is: DeepSeek takes galdor's levels,
	// mapping the ones it lacks to its nearest.
	thinking := req.Reasoning != nil && req.Reasoning.Enabled
	if thinking {
		out.Thinking = &wireThinking{Type: "enabled"}
		out.Effort = string(req.Reasoning.Effort)
	} else {
		out.Thinking = &wireThinking{Type: "disabled"}
	}

	for _, m := range req.Messages {
		wms, err := messageToWire(m)
		if err != nil {
			return nil, err
		}
		out.Messages = append(out.Messages, wms...)
	}

	for _, t := range req.Tools {
		out.Tools = append(out.Tools, wireTool{Type: "function", Function: &wireFuncDecl{
			Name: t.Name, Description: t.Description, Parameters: t.Schema,
		}})
	}
	if _, err := webTools(req.ProviderTools); err != nil {
		return nil, err
	}
	declared := req.ProviderTools
	if delegatesSearch(req) {
		// With function tools, web search runs through the search
		// function; see delegate.go.
		for _, t := range req.Tools {
			if t.Name == searchFuncName {
				return nil, fmt.Errorf("%w: function %q clashes with the web search function this adapter declares alongside function tools",
					provider.ErrInvalidRequest, searchFuncName)
			}
		}
		out.Tools = append(out.Tools, searchFuncDecl)
		declared = nil
		for _, t := range req.ProviderTools {
			if !isWebSearch(t) {
				declared = append(declared, t)
			}
		}
	}
	web, err := webTools(declared)
	if err != nil {
		return nil, err
	}
	out.Tools = append(out.Tools, web...)

	switch req.ToolChoice {
	case provider.ToolChoiceAuto:
		out.ToolChoice = json.RawMessage(`"auto"`)
	case provider.ToolChoiceNone:
		out.ToolChoice = json.RawMessage(`"none"`)
	case provider.ToolChoiceRequired:
		// Thinking mode rejects a forced tool choice: the call is then
		// the model's decision.
		if thinking {
			out.ToolChoice = json.RawMessage(`"auto"`)
		} else {
			out.ToolChoice = json.RawMessage(`"required"`)
		}
	}

	if rf := req.ResponseFormat; rf != nil {
		switch rf.Type {
		case provider.ResponseFormatJSONObject:
			out.ResponseFormat = &wireRespFormat{Type: "json_object"}
		case provider.ResponseFormatJSONSchema:
			// DeepSeek constrains output to a JSON object, not to a
			// schema; its JSON mode expects the prompt to describe the
			// object, so the schema goes in a system message.
			out.ResponseFormat = &wireRespFormat{Type: "json_object"}
			instr, _ := json.Marshal("Reply with one JSON object that conforms to this JSON Schema:\n" + string(rf.Schema))
			out.Messages = append([]wireMessage{{Role: "system", Content: instr}}, out.Messages...)
		}
	}

	if uid := req.Metadata["user_id"]; uid != "" {
		out.UserID = uid
	}
	return out, nil
}

// messageToWire translates one message. An assistant message that ran
// searches through the search function becomes several: each search
// round as it ran, then the rest of the turn.
func messageToWire(m schema.Message) ([]wireMessage, error) {
	switch m.Role {
	case schema.RoleSystem:
		return []wireMessage{{Role: "system", Content: jsonString(m.Text())}}, nil
	case schema.RoleUser:
		content, err := userContent(m.Content)
		if err != nil {
			return nil, err
		}
		return []wireMessage{{Role: "user", Content: content}}, nil
	case schema.RoleAssistant:
		return assistantToWire(m), nil
	case schema.RoleTool:
		if m.ToolCallID == "" {
			return nil, fmt.Errorf("%w: tool message without ToolCallID", provider.ErrInvalidRequest)
		}
		return []wireMessage{{Role: "tool", ToolCallID: m.ToolCallID, Content: jsonString(m.Text())}}, nil
	}
	return nil, fmt.Errorf("%w: unknown role %q", provider.ErrInvalidRequest, m.Role)
}

func assistantToWire(m schema.Message) []wireMessage {
	var out []wireMessage
	rest := m.Content
	mixed := false
	for i, p := range m.Content {
		r := roundFromPart(p)
		if r == nil {
			continue
		}
		out = append(out, r.Assistant)
		out = append(out, r.Results...)
		rest = m.Content[i+1:]
		mixed = len(r.Assistant.ToolCalls) > len(r.Results)
	}
	// A round that also called the caller's functions ended the turn,
	// and it already holds those calls.
	if mixed && len(rest) == 0 {
		return out
	}

	wm := wireMessage{Role: "assistant", ReasoningContent: joinThinking(rest)}
	if text := (schema.Message{Content: rest}).Text(); text != "" {
		wm.Content = jsonString(text)
	}
	// Steps of web tool calls go back unchanged, or the pages they read
	// leave the model's context.
	wm.ServerToolCalls = stepsFromParts(rest)
	for _, tc := range m.ToolCalls {
		args := string(tc.Arguments)
		if args == "" {
			args = "{}"
		}
		wm.ToolCalls = append(wm.ToolCalls, wireToolCall{
			ID: tc.ID, Type: "function", Function: wireFuncCall{Name: tc.Name, Arguments: args},
		})
	}
	return append(out, wm)
}

// userContent is a plain string when every part is text, and the list
// form when an image is present.
func userContent(parts []schema.ContentPart) (json.RawMessage, error) {
	hasImage := false
	for _, p := range parts {
		hasImage = hasImage || p.Type == schema.ContentTypeImage
	}
	if !hasImage {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == schema.ContentTypeText {
				b.WriteString(p.Text)
			}
		}
		return jsonString(b.String()), nil
	}
	out := make([]wireContentPart, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case schema.ContentTypeText:
			// Skip a blank part rather than emit a text part with no
			// text: omitempty drops the field and the API rejects the
			// whole turn, and since the turn stays in the history, every
			// later request of the thread too. This happens with an image
			// sent with no caption. Text with content is sent verbatim.
			if strings.TrimSpace(p.Text) == "" {
				continue
			}
			out = append(out, wireContentPart{Type: "text", Text: p.Text})
		case schema.ContentTypeImage:
			if p.Image == nil {
				return nil, fmt.Errorf("%w: image part with nil Image", provider.ErrInvalidRequest)
			}
			url := p.Image.URL
			if url == "" {
				if len(p.Image.Data) == 0 || p.Image.Media == "" {
					return nil, fmt.Errorf("%w: image part needs a URL, or Data with its Media type", provider.ErrInvalidRequest)
				}
				url = "data:" + p.Image.Media + ";base64," + base64.StdEncoding.EncodeToString(p.Image.Data)
			}
			out = append(out, wireContentPart{Type: "image_url", ImageURL: &wireImageURL{URL: url}})
		}
	}
	return json.Marshal(out)
}

func jsonString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// messageFromWire builds the assistant message: the web tool calls, the
// thinking, then the answer with its citations.
func messageFromWire(m wireMessage) schema.Message {
	msg := schema.Message{Role: schema.RoleAssistant}
	msg.Content = append(msg.Content, stepParts(m.ServerToolCalls)...)
	if m.ReasoningContent != "" {
		msg.Content = append(msg.Content, schema.ThinkingPart(m.ReasoningContent))
	}
	var text string
	if len(m.Content) > 0 {
		_ = json.Unmarshal(m.Content, &text)
	}
	if text != "" {
		p := schema.TextPart(text)
		if len(m.Annotations) > 0 {
			p.Grounding = annotationsGrounding(text, m.Annotations)
		}
		msg.Content = append(msg.Content, p)
	}
	for _, tc := range m.ToolCalls {
		msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
			ID: tc.ID, Name: tc.Function.Name, Arguments: json.RawMessage(tc.Function.Arguments),
		})
	}
	return msg
}

func responseFromWire(r *chatResponse, raw []byte) (*provider.Response, error) {
	if len(r.Choices) == 0 {
		return nil, provider.Classify(&provider.APIError{
			Provider: providerName, Kind: provider.ErrServer, Message: "response has no choices",
		})
	}
	c := r.Choices[0]
	msg := messageFromWire(c.Message)
	return &provider.Response{
		Message:     msg,
		StopReason:  stopReason(c.FinishReason, len(msg.ToolCalls) > 0),
		Usage:       usageFromWire(r.Usage),
		Model:       r.Model,
		ID:          r.ID,
		ProviderRaw: raw,
	}, nil
}

func usageFromWire(u wireUsage) schema.Usage {
	out := schema.Usage{
		InputTokens:     u.PromptTokens,
		OutputTokens:    u.CompletionTokens,
		CacheReadTokens: u.PromptCacheHitTokens,
	}
	if d := u.CompletionTokensDetails; d != nil {
		out.ReasoningTokens = d.ReasoningTokens
	}
	if s := u.ServerToolUse; s != nil {
		out.WebSearches = s.ToolSearch
	}
	return out
}

func stopReason(finish string, toolCalls bool) schema.StopReason {
	switch finish {
	case "stop":
		if toolCalls {
			return schema.StopReasonToolUse
		}
		return schema.StopReasonEndTurn
	case "tool_calls":
		return schema.StopReasonToolUse
	case "length":
		return schema.StopReasonMaxTokens
	case "content_filter":
		return schema.StopReasonRefusal
	case "":
		return ""
	}
	return schema.StopReason(finish)
}
