package anthropic

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// DefaultMaxTokens is the max_tokens value this adapter sends when the caller
// leaves provider.Request.MaxTokens nil. Anthropic's API requires max_tokens,
// so unlike the other adapters (which let the provider default apply) one must
// be chosen. 4096 is generous enough not to truncate typical answers; set
// Request.MaxTokens explicitly for longer outputs or cross-provider parity.
const DefaultMaxTokens = 4096

// buildRequest translates a galdor provider.Request into the Anthropic
// wire shape. It hoists the system prompt into the dedicated `system`
// field, drops tool-role messages back into the user role with a
// tool_result content block, and normalizes tool choice.
func buildRequest(req provider.Request, stream bool) (*messageRequest, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("%w: Model is required", provider.ErrInvalidRequest)
	}

	maxTokens := DefaultMaxTokens
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}

	out := &messageRequest{
		Model:         req.Model,
		MaxTokens:     maxTokens,
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		StopSequences: req.StopSequences,
		Stream:        stream,
	}

	if rc := req.Reasoning; rc != nil && rc.Enabled {
		if budgetThinkingOnly(req.Model) {
			// Models before 4.6 take a token budget. budget_tokens must
			// be >= 1024 and strictly less than max_tokens; default to the
			// minimum and grow max_tokens if it can't fit both the
			// reasoning and an answer.
			budget := rc.Budget
			if budget < 1024 {
				budget = 1024
			}
			if out.MaxTokens <= budget {
				out.MaxTokens = budget + maxTokens
			}
			out.Thinking = &wireThinking{Type: "enabled", BudgetTokens: budget}
		} else {
			// From 4.6 on thinking is adaptive: the model decides how much
			// to think and Effort sets the depth. A budget is rejected or
			// deprecated there, so Budget is not sent. Summarized display
			// returns readable reasoning; the default leaves the thinking
			// text empty on current models.
			out.Thinking = &wireThinking{Type: "adaptive", Display: "summarized"}
			if rc.Effort != "" {
				out.OutputConfig = &wireOutputConfig{Effort: string(rc.Effort)}
			}
		}
		// Thinking is incompatible with temperature / top_p tuning —
		// drop them so the request isn't rejected.
		out.Temperature = nil
		out.TopP = nil
	}

	for _, m := range req.Messages {
		switch m.Role {
		case schema.RoleSystem:
			// An empty text block is rejected outright: with omitempty on
			// the field the key disappears and the API answers
			// "text: Field required". A blank system message carries
			// nothing anyway, so it is dropped rather than sent; one that
			// is only whitespace carries nothing either.
			if text := m.Text(); strings.TrimSpace(text) != "" {
				out.System = append(out.System, wireSystemBlock{
					Type:         "text",
					Text:         text,
					CacheControl: cacheControl(m.CacheControl),
				})
			}
		case schema.RoleUser:
			wm, err := userMessageToWire(m)
			if err != nil {
				return nil, err
			}
			out.Messages = append(out.Messages, wm)
		case schema.RoleAssistant:
			wm, err := assistantMessageToWire(m)
			if err != nil {
				return nil, err
			}
			out.Messages = append(out.Messages, wm)
		case schema.RoleTool:
			// Anthropic carries tool results as content blocks under a
			// user-role message. Merge consecutive tool results into the
			// trailing user message when possible.
			block := wireContentBlock{
				Type:      "tool_result",
				ToolUseID: m.ToolCallID,
			}
			// A tool that ran and returned nothing is ordinary. Wrapping
			// that in an empty text block is not: the API requires the
			// text key, which omitempty removes. content is optional on a
			// tool_result, so leave it off instead — also when the result
			// is only whitespace.
			if text := m.Text(); strings.TrimSpace(text) != "" {
				block.Content = []wireContentBlock{{Type: "text", Text: text}}
			}
			if n := len(out.Messages); n > 0 && out.Messages[n-1].Role == "user" {
				out.Messages[n-1].Content = append(out.Messages[n-1].Content, block)
			} else {
				out.Messages = append(out.Messages, wireMessage{
					Role:    "user",
					Content: []wireContentBlock{block},
				})
			}
		default:
			return nil, fmt.Errorf("%w: unknown role %q", provider.ErrInvalidRequest, m.Role)
		}
	}

	if len(req.Tools) > 0 {
		out.Tools = make([]wireTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			out.Tools = append(out.Tools, wireTool{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: t.Schema,
			})
		}
	}
	declared, kinds, err := serverTools(req.ProviderTools)
	if err != nil {
		return nil, err
	}
	out.Tools = append(out.Tools, declared...)
	out.kinds = kinds
	if len(declared) > 0 {
		out.Container = lastContainer(req.Messages)
	}

	noForcedTool := forcedToolChoiceUnsupported(req.Model)
	if tc := toolChoiceToWire(req.ToolChoice); tc != nil {
		// Models that reject a forced tool_choice get "auto": the call
		// is then the model's decision, not a guarantee.
		if noForcedTool && tc.Type == "any" {
			tc = &wireToolChoice{Type: "auto"}
		}
		out.ToolChoice = tc
	}

	// Structured output. Models that reject a forced tool_choice take the
	// schema natively in output_config.format, and the JSON arrives as the
	// reply text; caller-supplied tools stay available.
	if rf := req.ResponseFormat; rf != nil && rf.Type == provider.ResponseFormatJSONSchema && noForcedTool {
		if out.OutputConfig == nil {
			out.OutputConfig = &wireOutputConfig{}
		}
		out.OutputConfig.Format = &wireOutputFormat{Type: "json_schema", Schema: rf.Schema}
	}
	// Other models express a schema-constrained request as a single forced
	// tool whose input_schema is the requested schema. The model "calls"
	// the tool with the structured result, which Generate unwraps back
	// into the message text. This overrides any caller-supplied function
	// tools and tool_choice. Server tools stay declared: the forced call
	// keeps them from running, but a history holding their blocks is
	// only accepted alongside them.
	if rf := req.ResponseFormat; rf != nil && rf.Type == provider.ResponseFormatJSONSchema && !noForcedTool {
		name := structuredToolName(rf.Name)
		out.Tools = append([]wireTool{{
			Name:        name,
			Description: "Respond by calling this tool with the structured result.",
			InputSchema: rf.Schema,
		}}, declared...)
		out.ToolChoice = &wireToolChoice{Type: "tool", Name: name}
	}

	if uid, ok := req.Metadata["user_id"]; ok && uid != "" {
		out.Metadata = &wireMetadata{UserID: uid}
	}

	return out, nil
}

func userMessageToWire(m schema.Message) (wireMessage, error) {
	blocks, err := partsToWire(m.Content, m.CacheControl)
	if err != nil {
		return wireMessage{}, err
	}
	if len(blocks) == 0 {
		return wireMessage{}, fmt.Errorf(
			"%w: user message has no content to send", provider.ErrInvalidRequest)
	}
	return wireMessage{Role: "user", Content: blocks}, nil
}

func assistantMessageToWire(m schema.Message) (wireMessage, error) {
	// Convert content WITHOUT applying cache_control yet: tool_use blocks are
	// appended after, and the cache breakpoint must land on the message's
	// LAST block so the tool calls are included in the cached prefix.
	blocks, err := partsToWire(m.Content, nil)
	if err != nil {
		return wireMessage{}, err
	}
	for _, tc := range m.ToolCalls {
		// Anthropic requires `input` on every tool_use block. With
		// omitempty on the field, empty/nil Arguments would drop the key
		// and the API rejects the turn — emit an empty object instead.
		input := tc.Arguments
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		blocks = append(blocks, wireContentBlock{
			Type:  "tool_use",
			ID:    tc.ID,
			Name:  tc.Name,
			Input: input,
		})
	}
	if len(blocks) == 0 {
		return wireMessage{}, fmt.Errorf(
			"%w: assistant message has neither content nor tool calls",
			provider.ErrInvalidRequest)
	}
	applyCacheControl(blocks, m.CacheControl)
	return wireMessage{Role: "assistant", Content: blocks}, nil
}

// applyCacheControl attaches the cache_control hint to the LAST block, which
// matches Anthropic's "cache up to and including this point" semantics.
func applyCacheControl(blocks []wireContentBlock, cc *schema.CacheControl) {
	if cc != nil && len(blocks) > 0 {
		blocks[len(blocks)-1].CacheControl = cacheControl(cc)
	}
}

func partsToWire(parts []schema.ContentPart, cc *schema.CacheControl) ([]wireContentBlock, error) {
	out := make([]wireContentBlock, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case schema.ContentTypeText:
			// Skip a blank part rather than emit {"type":"text"}: the
			// text key is dropped by omitempty and the API rejects the
			// whole turn with "text: Field required". A model that
			// answers with tool calls alone produces exactly this, so
			// the failure landed on an entirely normal exchange. A part
			// that is only whitespace carries nothing either and is
			// skipped the same way; text with content is sent verbatim.
			if strings.TrimSpace(p.Text) == "" {
				continue
			}
			block := wireContentBlock{Type: "text", Text: p.Text}
			// Citations go back as the API sent them, with their
			// encrypted index; another API's citations are left out.
			if g := p.Grounding; g != nil && g.Provider == providerName && len(g.Raw) > 0 {
				block.Citations = g.Raw
			}
			out = append(out, block)
		case schema.ContentTypeProviderToolCall, schema.ContentTypeProviderToolResult:
			if block, ok := providerToolToWire(p); ok {
				out = append(out, block)
			}
		case schema.ContentTypeImage:
			if p.Image == nil {
				return nil, fmt.Errorf("%w: image part with nil Image", provider.ErrInvalidRequest)
			}
			src, err := imageToWire(p.Image)
			if err != nil {
				return nil, err
			}
			out = append(out, wireContentBlock{Type: "image", Source: src})
		case schema.ContentTypeThinking:
			// Anthropic requires the signed thinking block echoed back in
			// the assistant turn that carries tool_use when extended
			// thinking is on, or it rejects the follow-up request — so a
			// Reasoning+tools loop can't complete without round-tripping
			// it. Resend it whenever we have the signature; skip unsigned
			// reasoning (resending it without a valid signature is
			// rejected, and it carries no continuation value).
			if p.Signature == "" {
				continue
			}
			out = append(out, wireContentBlock{
				Type:      "thinking",
				Thinking:  p.Text,
				Signature: p.Signature,
			})
		case schema.ContentTypeRedactedThinking:
			// Echo the encrypted blob back verbatim (carried in Signature)
			// so the model can continue. Skip if we somehow have no blob.
			if p.Signature == "" {
				continue
			}
			out = append(out, wireContentBlock{
				Type: "redacted_thinking",
				Data: p.Signature,
			})
		default:
			return nil, fmt.Errorf("%w: unsupported content type %q", provider.ErrInvalidRequest, p.Type)
		}
	}
	applyCacheControl(out, cc)
	return out, nil
}

func imageToWire(img *schema.ImageContent) (*wireImageSource, error) {
	switch {
	case img.URL != "":
		return &wireImageSource{Type: "url", URL: img.URL}, nil
	case len(img.Data) > 0:
		if img.Media == "" {
			return nil, fmt.Errorf("%w: inline image missing Media (MIME type)", provider.ErrInvalidRequest)
		}
		return &wireImageSource{
			Type:      "base64",
			MediaType: img.Media,
			Data:      base64.StdEncoding.EncodeToString(img.Data),
		}, nil
	default:
		return nil, fmt.Errorf("%w: image part with no URL or Data", provider.ErrInvalidRequest)
	}
}

func cacheControl(cc *schema.CacheControl) *wireCacheControl {
	if cc == nil {
		return nil
	}
	return &wireCacheControl{Type: cc.Type}
}

func toolChoiceToWire(c provider.ToolChoice) *wireToolChoice {
	switch c {
	case provider.ToolChoiceNone:
		return &wireToolChoice{Type: "none"}
	case provider.ToolChoiceRequired:
		return &wireToolChoice{Type: "any"}
	case provider.ToolChoiceAuto:
		return &wireToolChoice{Type: "auto"}
	default:
		return nil
	}
}

// responseFromWire collapses a non-streaming Anthropic response into a
// galdor provider.Response.
// structuredToolName is the name of the synthetic tool used to express a
// json_schema structured-output request. It reuses the caller's schema
// name when present so buildRequest and Generate agree on it.
func structuredToolName(name string) string {
	if name != "" {
		return name
	}
	return "structured_output"
}

// extractStructuredOutput rewrites a forced structured-output tool call
// into the message text (the structured JSON), so a json_schema request
// reads back like a normal text response. If no matching tool call is
// present (e.g. the model refused), resp is returned unchanged.
func extractStructuredOutput(resp *provider.Response, schemaName string) *provider.Response {
	name := structuredToolName(schemaName)
	for _, tc := range resp.Message.ToolCalls {
		if tc.Name == name {
			resp.Message = schema.Message{
				Role:    schema.RoleAssistant,
				Content: []schema.ContentPart{schema.TextPart(string(tc.Arguments))},
			}
			return resp
		}
	}
	return resp
}

func responseFromWire(r *messageResponse, raw []byte, declared map[string]schema.ProviderToolKind) *provider.Response {
	container := ""
	if r.Container != nil {
		container = r.Container.ID
	}
	return &provider.Response{
		Message:     messageFromWire(r.Content, declared, container),
		StopReason:  normalizeStopReason(r.StopReason),
		Usage:       usageFromWire(r.Usage),
		Model:       r.Model,
		ID:          r.ID,
		ProviderRaw: raw,
	}
}

// messageFromWire builds the assistant message from a response's content
// blocks, in their order. declared maps the request's server tools to
// their kinds; container is the code execution sandbox the response
// used, if any.
func messageFromWire(blocks []wireContentBlock, declared map[string]schema.ProviderToolKind, container string) schema.Message {
	msg := schema.Message{Role: schema.RoleAssistant}
	dec := newContentDecoder(declared, container)
	for _, b := range blocks {
		if part, ok := dec.part(b); ok {
			msg.Content = append(msg.Content, part)
			continue
		}
		switch b.Type {
		case "text":
			if b.Text != "" {
				msg.Content = append(msg.Content, schema.TextPart(b.Text))
			}
		case "tool_use":
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
				ID:        b.ID,
				Name:      b.Name,
				Arguments: b.Input,
			})
		case "thinking":
			// Thinking block. Keep the signature for the round-trip the
			// next turn needs; Message.Text() skips this part, so the
			// answer stays clean. A signed block is kept even with empty
			// text: models that omit the thinking text by default (and
			// think without being asked) return exactly that, and the
			// block must still be sent back unchanged.
			if b.Thinking != "" || b.Signature != "" {
				msg.Content = append(msg.Content, schema.ContentPart{
					Type:      schema.ContentTypeThinking,
					Text:      b.Thinking,
					Signature: b.Signature,
				})
			}
		case "redacted_thinking":
			// Encrypted reasoning with no plaintext. Preserve the opaque blob
			// (in Signature) so a Reasoning+tools follow-up can echo it back;
			// dropping it breaks the loop. Message.Text() skips this part.
			if b.Data != "" {
				msg.Content = append(msg.Content, schema.ContentPart{
					Type:      schema.ContentTypeRedactedThinking,
					Signature: b.Data,
				})
			}
		}
	}
	return msg
}

func usageFromWire(u wireUsage) schema.Usage {
	out := schema.Usage{
		InputTokens:         u.InputTokens,
		OutputTokens:        u.OutputTokens,
		CacheCreationTokens: u.CacheCreationInputTokens,
		CacheReadTokens:     u.CacheReadInputTokens,
	}
	if u.ServerToolUse != nil {
		out.WebSearches = u.ServerToolUse.WebSearchRequests
	}
	return out
}

func normalizeStopReason(s string) schema.StopReason {
	switch s {
	case "end_turn":
		return schema.StopReasonEndTurn
	case "max_tokens":
		return schema.StopReasonMaxTokens
	case "tool_use":
		return schema.StopReasonToolUse
	case "stop_sequence":
		return schema.StopReasonStopSequence
	case "refusal":
		return schema.StopReasonRefusal
	case "pause_turn":
		return schema.StopReasonPauseTurn
	case "":
		return ""
	default:
		return schema.StopReason(s)
	}
}
