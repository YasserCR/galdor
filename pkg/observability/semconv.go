package observability

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// semconvProviderName maps an adapter's Name() to the gen_ai.provider.name
// value the GenAI semantic conventions define for it. Names with no
// well-known value pass through unchanged.
func semconvProviderName(name string) string {
	switch strings.ToLower(name) {
	case "google", "gemini":
		return "gcp.gemini"
	case "vertex", "vertex_ai":
		return "gcp.vertex_ai"
	case "bedrock":
		return "aws.bedrock"
	case "xai", "grok":
		return "x_ai"
	case "moonshot":
		return "moonshot_ai"
	}
	return name
}

// semconvFinishReason maps a galdor stop reason to the finish reasons the
// GenAI semantic conventions define. Unknown reasons pass through.
func semconvFinishReason(r schema.StopReason) string {
	switch r {
	case schema.StopReasonEndTurn, schema.StopReasonStopSequence:
		return "stop"
	case schema.StopReasonMaxTokens:
		return "length"
	case schema.StopReasonToolUse:
		return "tool_call"
	case schema.StopReasonRefusal:
		return "content_filter"
	}
	return string(r)
}

// errorType names a failure for error.type: the provider error kind when
// there is one, the context error, or "_OTHER".
func errorType(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, provider.ErrAuth):
		return "auth"
	case errors.Is(err, provider.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, provider.ErrContextWindow):
		return "context_window_exceeded"
	case errors.Is(err, provider.ErrInvalidRequest):
		return "invalid_request"
	case errors.Is(err, provider.ErrServer):
		return "server_error"
	case errors.Is(err, provider.ErrUnsupported):
		return "unsupported"
	}
	return "_OTHER"
}

// inputModality is the gen_ai.token.modality of a request's input tokens:
// "text", or "unknown" when the request also carries images, whose share
// of the count the providers don't report.
func inputModality(msgs []schema.Message) string {
	for _, m := range msgs {
		for _, p := range m.Content {
			if p.Type == schema.ContentTypeImage {
				return "unknown"
			}
		}
	}
	return "text"
}

// Part types galdor writes beyond the ones the conventions define.
const (
	partRedactedReasoning  = "galdor.redacted_reasoning"
	partProviderToolCall   = "galdor.provider_tool_call"
	partProviderToolResult = "galdor.provider_tool_result"
	partOther              = "_OTHER"
)

// semconvMessage is a message in the conventions' format. CacheControl is
// a galdor extension; the format allows extra properties.
type semconvMessage struct {
	Role         string               `json:"role"`
	Parts        []semconvPart        `json:"parts"`
	Name         string               `json:"name,omitempty"`
	CacheControl *schema.CacheControl `json:"cache_control,omitempty"`
}

// semconvPart is one part of a message. Signature, ArgumentsRaw and
// TypeOriginal's companions are galdor extensions.
type semconvPart struct {
	Type         string          `json:"type"`
	TypeOriginal string          `json:"type_original,omitempty"`
	Content      string          `json:"content,omitempty"`
	ID           string          `json:"id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Arguments    json.RawMessage `json:"arguments,omitempty"`
	ArgumentsRaw string          `json:"arguments_raw,omitempty"`
	Response     json.RawMessage `json:"response,omitempty"`
	Modality     string          `json:"modality,omitempty"`
	MimeType     string          `json:"mime_type,omitempty"`
	URI          string          `json:"uri,omitempty"`
	Signature    string          `json:"signature,omitempty"`
	// ProviderTool carries a provider tool part; Grounding a text part's
	// citations.
	ProviderTool *schema.ProviderToolContent `json:"provider_tool,omitempty"`
	Grounding    *schema.Grounding           `json:"grounding,omitempty"`
}

type semconvToolDef struct {
	Type          string          `json:"type"`
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	Parameters    json.RawMessage `json:"parameters,omitempty"`
	ParametersRaw string          `json:"parameters_raw,omitempty"`
}

// contentParts converts content parts. Reasoning is dropped unless
// withReasoning is set.
func contentParts(content []schema.ContentPart, withReasoning bool) []semconvPart {
	out := make([]semconvPart, 0, len(content))
	for _, p := range content {
		switch p.Type {
		case schema.ContentTypeText:
			out = append(out, semconvPart{Type: "text", Content: p.Text, Grounding: p.Grounding})
		case schema.ContentTypeProviderToolCall:
			out = append(out, semconvPart{Type: partProviderToolCall, ProviderTool: p.ProviderTool})
		case schema.ContentTypeProviderToolResult:
			out = append(out, semconvPart{Type: partProviderToolResult, ProviderTool: p.ProviderTool})
		case schema.ContentTypeThinking:
			if withReasoning {
				out = append(out, semconvPart{Type: "reasoning", Content: p.Text, Signature: p.Signature})
			}
		case schema.ContentTypeRedactedThinking:
			if withReasoning {
				out = append(out, semconvPart{Type: partRedactedReasoning, Signature: p.Signature})
			}
		case schema.ContentTypeImage:
			if p.Image == nil {
				continue
			}
			if len(p.Image.Data) > 0 {
				out = append(out, semconvPart{
					Type: "blob", Modality: "image", MimeType: p.Image.Media, URI: p.Image.URL,
					Content: base64.StdEncoding.EncodeToString(p.Image.Data),
				})
			} else {
				out = append(out, semconvPart{Type: "uri", Modality: "image", MimeType: p.Image.Media, URI: p.Image.URL})
			}
		default:
			out = append(out, semconvPart{Type: partOther, TypeOriginal: string(p.Type), Content: p.Text, Signature: p.Signature})
		}
	}
	return out
}

// toSemconv converts a message. A tool message becomes a single
// tool_call_response part whose response is the text, or the list of
// parts when the result is not a single text part.
func toSemconv(m schema.Message, withReasoning bool) semconvMessage {
	sm := semconvMessage{Role: string(m.Role), Name: m.Name, CacheControl: m.CacheControl}
	if m.Role == schema.RoleTool {
		part := semconvPart{Type: "tool_call_response", ID: m.ToolCallID}
		switch {
		case len(m.Content) == 1 && m.Content[0].Type == schema.ContentTypeText:
			part.Response, _ = json.Marshal(m.Content[0].Text)
		case len(m.Content) > 0:
			part.Response, _ = json.Marshal(contentParts(m.Content, withReasoning))
		}
		sm.Parts = append(sm.Parts, part)
	} else {
		sm.Parts = contentParts(m.Content, withReasoning)
	}
	for _, tc := range m.ToolCalls {
		part := semconvPart{Type: "tool_call", ID: tc.ID, Name: tc.Name, Signature: tc.Signature}
		if len(tc.Arguments) == 0 || json.Valid(tc.Arguments) {
			part.Arguments = tc.Arguments
		} else {
			part.ArgumentsRaw = string(tc.Arguments)
		}
		sm.Parts = append(sm.Parts, part)
	}
	if sm.Parts == nil {
		sm.Parts = []semconvPart{}
	}
	return sm
}

// fromParts rebuilds content parts and tool calls.
func fromParts(parts []semconvPart) ([]schema.ContentPart, []schema.ToolCall, error) {
	var content []schema.ContentPart
	var calls []schema.ToolCall
	for _, p := range parts {
		switch p.Type {
		case "text":
			part := schema.TextPart(p.Content)
			part.Grounding = p.Grounding
			content = append(content, part)
		case partProviderToolCall:
			content = append(content, schema.ContentPart{Type: schema.ContentTypeProviderToolCall, ProviderTool: p.ProviderTool})
		case partProviderToolResult:
			content = append(content, schema.ContentPart{Type: schema.ContentTypeProviderToolResult, ProviderTool: p.ProviderTool})
		case "reasoning":
			content = append(content, schema.ContentPart{Type: schema.ContentTypeThinking, Text: p.Content, Signature: p.Signature})
		case partRedactedReasoning:
			content = append(content, schema.ContentPart{Type: schema.ContentTypeRedactedThinking, Signature: p.Signature})
		case "blob":
			data, err := base64.StdEncoding.DecodeString(p.Content)
			if err != nil {
				return nil, nil, fmt.Errorf("blob part: %w", err)
			}
			content = append(content, schema.ContentPart{Type: schema.ContentTypeImage,
				Image: &schema.ImageContent{Data: data, Media: p.MimeType, URL: p.URI}})
		case "uri":
			content = append(content, schema.ContentPart{Type: schema.ContentTypeImage,
				Image: &schema.ImageContent{URL: p.URI, Media: p.MimeType}})
		case "tool_call":
			args := p.Arguments
			if p.ArgumentsRaw != "" {
				args = json.RawMessage(p.ArgumentsRaw)
			}
			calls = append(calls, schema.ToolCall{ID: p.ID, Name: p.Name, Arguments: args, Signature: p.Signature})
		case partOther:
			content = append(content, schema.ContentPart{Type: schema.ContentType(p.TypeOriginal), Text: p.Content, Signature: p.Signature})
		}
	}
	return content, calls, nil
}

func fromSemconv(sm semconvMessage) (schema.Message, error) {
	m := schema.Message{Role: schema.Role(sm.Role), Name: sm.Name, CacheControl: sm.CacheControl}
	parts := sm.Parts
	if m.Role == schema.RoleTool {
		var rest []semconvPart
		for _, p := range parts {
			if p.Type != "tool_call_response" {
				rest = append(rest, p)
				continue
			}
			m.ToolCallID = p.ID
			var text string
			var nested []semconvPart
			switch {
			case len(p.Response) == 0:
			case json.Unmarshal(p.Response, &text) == nil:
				m.Content = append(m.Content, schema.TextPart(text))
			case json.Unmarshal(p.Response, &nested) == nil:
				content, _, err := fromParts(nested)
				if err != nil {
					return schema.Message{}, err
				}
				m.Content = append(m.Content, content...)
			default:
				// A response written by another instrumentation.
				m.Content = append(m.Content, schema.TextPart(string(p.Response)))
			}
		}
		parts = rest
	}
	content, calls, err := fromParts(parts)
	if err != nil {
		return schema.Message{}, err
	}
	m.Content = append(m.Content, content...)
	m.ToolCalls = calls
	return m, nil
}

// encodeInputMessages renders a request's messages as
// gen_ai.input.messages. System messages stay in place with role
// "system": galdor carries them in the chat history, which the
// conventions record there rather than in gen_ai.system_instructions.
// Reasoning sent back with earlier assistant turns is included only with
// withReasoning.
func encodeInputMessages(msgs []schema.Message, withReasoning bool) string {
	out := make([]semconvMessage, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, toSemconv(m, withReasoning))
	}
	return encodeJSON(out)
}

// encodeOutputMessage renders the response message as
// gen_ai.output.messages. Reasoning is included only with withReasoning.
func encodeOutputMessage(m schema.Message, withReasoning bool) string {
	if m.Role == "" {
		m.Role = schema.RoleAssistant
	}
	sm := toSemconv(m, withReasoning)
	if len(sm.Parts) == 0 {
		return ""
	}
	return encodeJSON([]semconvMessage{sm})
}

func encodeToolDefinitions(tools []schema.ToolDef) string {
	defs := make([]semconvToolDef, 0, len(tools))
	for _, t := range tools {
		d := semconvToolDef{Type: "function", Name: t.Name, Description: t.Description}
		if len(t.Schema) == 0 || json.Valid(t.Schema) {
			d.Parameters = t.Schema
		} else {
			d.ParametersRaw = string(t.Schema)
		}
		defs = append(defs, d)
	}
	return encodeJSON(defs)
}

// DecodeInputMessages rebuilds the request messages from a recorded
// gen_ai.input.messages attribute.
func DecodeInputMessages(raw string) ([]schema.Message, error) {
	return decodeMessages(raw)
}

// DecodeOutputMessages rebuilds the response messages from a recorded
// gen_ai.output.messages attribute. galdor records one.
func DecodeOutputMessages(raw string) ([]schema.Message, error) {
	return decodeMessages(raw)
}

func decodeMessages(raw string) ([]schema.Message, error) {
	var sms []semconvMessage
	if err := json.Unmarshal([]byte(raw), &sms); err != nil {
		return nil, fmt.Errorf("observability: decode messages: %w", err)
	}
	out := make([]schema.Message, 0, len(sms))
	for _, sm := range sms {
		m, err := fromSemconv(sm)
		if err != nil {
			return nil, fmt.Errorf("observability: decode messages: %w", err)
		}
		out = append(out, m)
	}
	return out, nil
}

// DecodeToolDefinitions rebuilds the request's tools from a recorded
// gen_ai.tool.definitions attribute.
func DecodeToolDefinitions(raw string) ([]schema.ToolDef, error) {
	var defs []semconvToolDef
	if err := json.Unmarshal([]byte(raw), &defs); err != nil {
		return nil, fmt.Errorf("observability: decode tool definitions: %w", err)
	}
	out := make([]schema.ToolDef, 0, len(defs))
	for _, d := range defs {
		td := schema.ToolDef{Name: d.Name, Description: d.Description, Schema: d.Parameters}
		if d.ParametersRaw != "" {
			td.Schema = json.RawMessage(d.ParametersRaw)
		}
		out = append(out, td)
	}
	return out, nil
}

// encodeJSON marshals v, returning "" for an empty slice or on error.
func encodeJSON[T any](v []T) string {
	if len(v) == 0 {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
