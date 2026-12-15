package deepseek

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Generate implements provider.Provider.
func (p *Provider) Generate(ctx context.Context, req provider.Request) (*provider.Response, error) {
	if err := p.Capabilities().ValidateRequest(req); err != nil {
		return nil, err
	}
	wire, err := buildRequest(req, false)
	if err != nil {
		return nil, err
	}
	r, raw, err := p.complete(ctx, wire)
	if err != nil {
		return nil, err
	}
	if !delegatesSearch(req) {
		return responseFromWire(r, raw)
	}

	// Each turn that calls the search function runs its searches and
	// goes back to the model, until it answers or calls the caller's
	// functions.
	var parts []schema.ContentPart
	var usage schema.Usage
	for round := 1; ; round++ {
		if len(r.Choices) == 0 {
			return responseFromWire(r, raw)
		}
		msg := r.Choices[0].Message
		usage = usage.Add(usageFromWire(r.Usage))
		search, others := splitSearchCalls(msg.ToolCalls)
		if len(search) == 0 {
			resp, err := responseFromWire(r, raw)
			if err != nil {
				return nil, err
			}
			resp.Message.Content = append(parts, resp.Message.Content...)
			resp.Usage = usage
			return resp, nil
		}
		rec, roundParts, u, err := p.runRound(ctx, req, msg, search, round)
		if err != nil {
			return nil, err
		}
		usage = usage.Add(u)
		parts = append(parts, roundParts...)
		if len(others) > 0 {
			return &provider.Response{
				Message:     schema.Message{Role: schema.RoleAssistant, Content: parts, ToolCalls: toolCallsFromWire(others)},
				StopReason:  schema.StopReasonToolUse,
				Usage:       usage,
				Model:       r.Model,
				ID:          r.ID,
				ProviderRaw: raw,
			}, nil
		}
		continueAfterRound(wire, rec)
		if r, raw, err = p.complete(ctx, wire); err != nil {
			return nil, err
		}
	}
}

// complete sends a non-streaming request and decodes the reply.
func (p *Provider) complete(ctx context.Context, wire *chatRequest) (*chatResponse, []byte, error) {
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, nil, err
	}
	httpReq, err := p.newRequest(ctx, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, nil, normalizeHTTPError(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	var r chatResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, nil, provider.Classify(&provider.APIError{
			Provider: providerName, Kind: provider.ErrServer, Message: "decode response: " + err.Error(),
		})
	}
	return &r, raw, nil
}
