package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// API selects which OpenAI endpoint a Provider talks to.
type API string

const (
	// APIChatCompletions is /v1/chat/completions, the default. Every
	// OpenAI-compatible server speaks it.
	APIChatCompletions API = "chat_completions"

	// APIResponses is /v1/responses. OpenAI's newer models need it to
	// combine function tools with reasoning. Requests are sent with
	// store=false, so OpenAI keeps no conversation state.
	APIResponses API = "responses"
)

// generateResponses is Generate over the Responses API.
func (p *Provider) generateResponses(ctx context.Context, req provider.Request) (*provider.Response, error) {
	wire, err := buildResponsesRequest(req, false)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	httpReq, err := p.newRequest(ctx, "/responses", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, p.normalizeHTTPError(resp)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var r respResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, provider.Classify(&provider.APIError{
			Provider: p.name,
			Kind:     provider.ErrServer,
			Message:  "decode response: " + err.Error(),
		})
	}
	if err := respFailure(p.name, &r); err != nil {
		return nil, err
	}
	out := responseFromResponses(&r)
	out.ProviderRaw = raw
	return out, nil
}

// nonReasoningFamilies are the model ID prefixes of OpenAI models that
// do not reason. They reject a request that asks for encrypted reasoning.
var nonReasoningFamilies = []string{"gpt-4", "gpt-3.5", "chatgpt-"}

// reasons reports whether model reasons, so its reasoning can be asked
// back encrypted. A gateway prefix ("openai/gpt-4.1-mini") is ignored.
// Model IDs outside the known non-reasoning families count as reasoning
// models, as current OpenAI models are.
func reasons(model string) bool {
	id := strings.ToLower(model[strings.LastIndex(model, "/")+1:])
	for _, family := range nonReasoningFamilies {
		if strings.HasPrefix(id, family) {
			return false
		}
	}
	return true
}

// buildResponsesRequest translates a galdor provider.Request into the
// Responses API wire shape.
func buildResponsesRequest(req provider.Request, stream bool) (*respRequest, error) {
	if req.Model == "" {
		return nil, fmt.Errorf("%w: Model is required", provider.ErrInvalidRequest)
	}
	if len(req.StopSequences) > 0 {
		return nil, fmt.Errorf("%w: the Responses API does not support stop sequences", provider.ErrInvalidRequest)
	}

	out := &respRequest{
		Model:           req.Model,
		MaxOutputTokens: req.MaxTokens,
		Temperature:     req.Temperature,
		TopP:            req.TopP,
		Stream:          stream,
		// Nothing is stored server-side, so reasoning comes back
		// encrypted to be replayed on the next turn.
		Store: false,
	}
	if reasons(req.Model) {
		out.Include = []string{"reasoning.encrypted_content"}
	}

	for _, m := range req.Messages {
		items, err := messageToItems(m)
		if err != nil {
			return nil, err
		}
		out.Input = append(out.Input, items...)
	}

	for _, t := range req.Tools {
		out.Tools = append(out.Tools, respTool{
			Type:        "function",
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.Schema,
		})
	}
	builtin, include, err := builtinTools(req.ProviderTools)
	if err != nil {
		return nil, err
	}
	out.Tools = append(out.Tools, builtin...)
	out.Include = append(out.Include, include...)
	if tc := toolChoiceToWire(req.ToolChoice); tc != nil {
		out.ToolChoice = tc
	}

	if rf := req.ResponseFormat; rf != nil {
		switch rf.Type {
		case provider.ResponseFormatJSONObject:
			out.Text = &respText{Format: respFormat{Type: "json_object"}}
		case provider.ResponseFormatJSONSchema:
			name := rf.Name
			if name == "" {
				name = "response"
			}
			out.Text = &respText{Format: respFormat{
				Type:   "json_schema",
				Name:   name,
				Schema: rf.Schema,
				Strict: true,
			}}
		}
	}

	if rc := req.Reasoning; rc != nil && rc.Enabled {
		effort := string(rc.Effort)
		if effort == "" {
			effort = string(provider.ReasoningEffortMedium)
		}
		out.Reasoning = &respReasoning{Effort: effort, Summary: "auto"}
		// Reasoning models reject sampling parameters.
		out.Temperature = nil
		out.TopP = nil
	}

	if uid, ok := req.Metadata["user_id"]; ok && uid != "" {
		out.User = uid
	}
	return out, nil
}

// messageToItems converts one schema.Message into Responses input items.
// An assistant turn can become several: its encrypted reasoning, its
// text, then one function_call per tool call, in the order the API
// produced them.
func messageToItems(m schema.Message) ([]respItem, error) {
	switch m.Role {
	case schema.RoleSystem, schema.RoleUser:
		content, err := inputContent(m.Content)
		if err != nil {
			return nil, err
		}
		return []respItem{{Role: string(m.Role), Content: content}}, nil

	case schema.RoleAssistant:
		var items []respItem
		var text strings.Builder
		// flush sends the text gathered so far as one assistant message,
		// so text and the items around it keep their order.
		flush := func() error {
			if text.Len() == 0 {
				return nil
			}
			raw, err := json.Marshal(text.String())
			if err != nil {
				return err
			}
			items = append(items, respItem{Role: "assistant", Content: raw})
			text.Reset()
			return nil
		}
		for _, p := range m.Content {
			switch p.Type {
			case schema.ContentTypeText:
				text.WriteString(p.Text)
			case schema.ContentTypeProviderToolCall, schema.ContentTypeProviderToolResult:
				// Only items this API produced go back; another API's
				// are left out.
				if it, ok := builtinItem(p); ok {
					if err := flush(); err != nil {
						return nil, err
					}
					items = append(items, it)
				}
			case schema.ContentTypeThinking:
				// Only reasoning this API produced can be replayed:
				// it carries the encrypted content as its signature.
				if p.Signature == "" {
					continue
				}
				summary := []respSummary{}
				if p.Text != "" {
					summary = append(summary, respSummary{Type: "summary_text", Text: p.Text})
				}
				if err := flush(); err != nil {
					return nil, err
				}
				items = append(items, respItem{
					Type:             "reasoning",
					Summary:          &summary,
					EncryptedContent: p.Signature,
				})
			}
		}
		if err := flush(); err != nil {
			return nil, err
		}
		for _, tc := range m.ToolCalls {
			items = append(items, respItem{
				Type:      "function_call",
				CallID:    tc.ID,
				Name:      tc.Name,
				Arguments: string(tc.Arguments),
			})
		}
		return items, nil

	case schema.RoleTool:
		if m.ToolCallID == "" {
			return nil, fmt.Errorf("%w: tool message without ToolCallID", provider.ErrInvalidRequest)
		}
		return []respItem{{
			Type:   "function_call_output",
			CallID: m.ToolCallID,
			Output: m.Text(),
		}}, nil

	default:
		return nil, fmt.Errorf("%w: unknown role %q", provider.ErrInvalidRequest, m.Role)
	}
}

// inputContent returns a plain string when every part is text, and the
// list form when an image is present.
func inputContent(parts []schema.ContentPart) (json.RawMessage, error) {
	allText := true
	for _, p := range parts {
		if p.Type == schema.ContentTypeImage {
			allText = false
			break
		}
	}
	if allText {
		var text strings.Builder
		for _, p := range parts {
			if p.Type == schema.ContentTypeText {
				text.WriteString(p.Text)
			}
		}
		return json.Marshal(text.String())
	}
	out := make([]respContent, 0, len(parts))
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
			out = append(out, respContent{Type: "input_text", Text: p.Text})
		case schema.ContentTypeImage:
			if p.Image == nil {
				return nil, fmt.Errorf("%w: image part with nil Image", provider.ErrInvalidRequest)
			}
			url, err := imageToURL(p.Image)
			if err != nil {
				return nil, err
			}
			out = append(out, respContent{Type: "input_image", ImageURL: url})
		}
	}
	return json.Marshal(out)
}

// responseFromResponses collapses a Responses API response into a galdor
// provider.Response.
func responseFromResponses(r *respResponse) *provider.Response {
	msg := schema.Message{Role: schema.RoleAssistant}
	refused := false
	var text strings.Builder
	// A reply with built-in tool items or citations keeps each part in
	// output order; any other keeps its text as one part.
	structured := hasBuiltinContent(r.Output)
	if structured {
		msg.Content, refused = orderedContent(r.Output)
	}
	for i := range r.Output {
		if structured && r.Output[i].Type != "function_call" {
			continue
		}
		it := &r.Output[i]
		switch it.Type {
		case "reasoning":
			if p, ok := reasoningPart(it); ok {
				msg.Content = append(msg.Content, p)
			}
		case "message":
			t, refusal := outputText(it.Content)
			text.WriteString(t)
			refused = refused || refusal
		case "function_call":
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
				ID:        it.CallID,
				Name:      it.Name,
				Arguments: json.RawMessage(it.Arguments),
			})
		}
	}
	if text.Len() > 0 {
		msg.Content = append(msg.Content, schema.TextPart(text.String()))
	}
	return &provider.Response{
		Message:    msg,
		StopReason: respStopReason(r, len(msg.ToolCalls) > 0, refused),
		Usage:      respUsageFromWire(r.Usage),
		Model:      r.Model,
		ID:         r.ID,
	}
}

// reasoningPart turns a reasoning item into a thinking part: the summary
// as its text, the encrypted content as its signature. An item with
// neither is dropped.
func reasoningPart(it *respItem) (schema.ContentPart, bool) {
	var text strings.Builder
	if it.Summary != nil {
		for _, s := range *it.Summary {
			if text.Len() > 0 && s.Text != "" {
				text.WriteString("\n\n")
			}
			text.WriteString(s.Text)
		}
	}
	if text.Len() == 0 && it.EncryptedContent == "" {
		return schema.ContentPart{}, false
	}
	p := schema.ThinkingPart(text.String())
	p.Signature = it.EncryptedContent
	return p, true
}

// outputText concatenates the output_text parts of a message item. A
// refusal part is returned as text too, and reported.
func outputText(raw json.RawMessage) (string, bool) {
	var parts []respContent
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", false
	}
	var b strings.Builder
	refused := false
	for _, p := range parts {
		switch p.Type {
		case "output_text":
			b.WriteString(p.Text)
		case "refusal":
			b.WriteString(p.Refusal)
			refused = true
		}
	}
	return b.String(), refused
}

func respStopReason(r *respResponse, toolUse, refused bool) schema.StopReason {
	switch {
	case refused:
		return schema.StopReasonRefusal
	case r.Status == "incomplete" && r.IncompleteDetails != nil:
		switch r.IncompleteDetails.Reason {
		case "max_output_tokens":
			return schema.StopReasonMaxTokens
		case "content_filter":
			return schema.StopReasonRefusal
		default:
			return schema.StopReason(r.IncompleteDetails.Reason)
		}
	case toolUse:
		return schema.StopReasonToolUse
	default:
		return schema.StopReasonEndTurn
	}
}

func respUsageFromWire(u *respUsage) schema.Usage {
	if u == nil {
		return schema.Usage{}
	}
	out := schema.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens}
	if d := u.InputTokensDetails; d != nil {
		out.CacheReadTokens = d.CachedTokens
		out.CacheCreationTokens = d.CacheWriteTokens
	}
	if d := u.OutputTokensDetails; d != nil {
		out.ReasoningTokens = d.ReasoningTokens
	}
	return out
}

// respFailure reports a response whose status is "failed" as an error.
func respFailure(name string, r *respResponse) error {
	if r.Status != "failed" {
		return nil
	}
	ae := &provider.APIError{Provider: name, Kind: provider.ErrServer, Message: "response failed"}
	if r.Error != nil {
		if r.Error.Message != "" {
			ae.Message = r.Error.Message
		}
		if k := kindForType("", string(r.Error.Code)); k != nil {
			ae.Kind = k
		}
	}
	return provider.Classify(ae)
}
