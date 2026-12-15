package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// streamResponses is Stream over the Responses API.
func (p *Provider) streamResponses(ctx context.Context, req provider.Request) (provider.StreamReader, error) {
	wire, err := buildResponsesRequest(req, true)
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
	httpReq.Header.Set("accept", "text/event-stream")

	resp, err := p.httpClient.Do(httpReq) //nolint:bodyclose // closed by respStreamReader.Close
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, p.normalizeHTTPError(resp)
	}
	return &respStreamReader{
		name:    p.name,
		body:    resp.Body,
		scanner: newSSEScanner(resp.Body),
		calls:   map[int]*respCall{},
	}, nil
}

// respStreamReader decodes Responses API events. Unlike Chat Completions,
// the stream has no [DONE] sentinel: it ends with response.completed or
// response.incomplete, which carry the final usage and status.
type respStreamReader struct {
	name     string
	body     io.ReadCloser
	scanner  *sseScanner
	calls    map[int]*respCall // function calls by output_index
	thinking []schema.ContentPart
	refused  bool
	started  bool
	stopped  bool
	closed   bool
	pending  []provider.Event
}

type respCall struct {
	id   string
	sent bool // whether any argument text has been emitted
}

// Recv implements provider.StreamReader.
func (r *respStreamReader) Recv(ctx context.Context) (provider.Event, error) {
	for {
		if r.closed {
			return provider.Event{}, io.EOF
		}
		if err := ctx.Err(); err != nil {
			return provider.Event{}, err
		}
		if len(r.pending) > 0 {
			ev := r.pending[0]
			r.pending = r.pending[1:]
			return ev, nil
		}
		if r.stopped {
			return provider.Event{}, io.EOF
		}

		stop := watchBody(ctx, r.body)
		line, ok, err := r.scanner.nextLine()
		stop()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return provider.Event{}, ctxErr
			}
			return provider.Event{}, err
		}
		if !ok {
			r.stopped = true
			if body, none := r.scanner.noStream(); none {
				return provider.Event{}, noStreamError(r.name, body)
			}
			return provider.Event{}, errors.New(r.name + ": stream ended before the response completed")
		}

		var ev respEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if err := r.handle(&ev); err != nil {
			r.stopped = true
			return provider.Event{}, err
		}
	}
}

// handle maps one event into zero or more provider.Events on r.pending.
func (r *respStreamReader) handle(ev *respEvent) error {
	switch ev.Type {
	case "response.created", "response.in_progress":
		if !r.started && ev.Response != nil {
			r.started = true
			r.pending = append(r.pending, provider.Event{
				Type:       provider.EventMessageStart,
				Model:      ev.Response.Model,
				ResponseID: ev.Response.ID,
			})
		}

	case "response.output_text.delta", "response.refusal.delta":
		if ev.Type == "response.refusal.delta" {
			r.refused = true
		}
		if ev.Delta != "" {
			r.pending = append(r.pending, provider.Event{
				Type:         provider.EventContentDelta,
				ContentDelta: ev.Delta,
			})
		}

	case "response.output_item.added":
		if ev.Item != nil && ev.Item.Type == "function_call" {
			r.calls[ev.OutputIndex] = &respCall{id: ev.Item.CallID}
			r.pending = append(r.pending, provider.Event{
				Type: provider.EventToolCallDelta,
				ToolCallDelta: &provider.ToolCallDelta{
					ID:   ev.Item.CallID,
					Name: ev.Item.Name,
				},
			})
		}

	case "response.function_call_arguments.delta":
		if c, ok := r.calls[ev.OutputIndex]; ok && ev.Delta != "" {
			c.sent = true
			r.pending = append(r.pending, provider.Event{
				Type:          provider.EventToolCallDelta,
				ToolCallDelta: &provider.ToolCallDelta{ID: c.id, ArgumentsDelta: ev.Delta},
			})
		}

	case "response.output_item.done":
		if ev.Item == nil {
			break
		}
		switch ev.Item.Type {
		case "reasoning":
			if p, ok := reasoningPart(ev.Item); ok {
				r.thinking = append(r.thinking, p)
			}
		case "function_call":
			// Arguments that arrived only on the finished item.
			if c, ok := r.calls[ev.OutputIndex]; ok && !c.sent && ev.Item.Arguments != "" {
				c.sent = true
				r.pending = append(r.pending, provider.Event{
					Type:          provider.EventToolCallDelta,
					ToolCallDelta: &provider.ToolCallDelta{ID: c.id, ArgumentsDelta: ev.Item.Arguments},
				})
			}
		}

	case "response.completed", "response.incomplete":
		r.stopped = true
		stop := provider.Event{Type: provider.EventMessageStop}
		if ev.Response != nil {
			stop.StopReason = respStopReason(ev.Response, len(r.calls) > 0, r.refused)
			stop.Usage = respUsageFromWire(ev.Response.Usage)
			stop.Model = ev.Response.Model
		}
		if len(r.thinking) > 0 {
			stop.Message = &schema.Message{Role: schema.RoleAssistant, Content: r.thinking}
		}
		// Built-in tool items and citations are read from the finished
		// response, which holds every output item in order.
		if ev.Response != nil && hasBuiltinContent(ev.Response.Output) {
			content, refused := orderedContent(ev.Response.Output)
			stop.Message = &schema.Message{Role: schema.RoleAssistant, Content: content}
			if refused {
				stop.StopReason = schema.StopReasonRefusal
			}
		}
		r.pending = append(r.pending, stop)

	case "response.failed":
		if ev.Response != nil {
			if err := respFailure(r.name, ev.Response); err != nil {
				return err
			}
		}
		return provider.Classify(&provider.APIError{Provider: r.name, Kind: provider.ErrServer, Message: "response failed"})

	case "error":
		ae := &provider.APIError{Provider: r.name, Message: ev.Message}
		if k := kindForType("", string(ev.Code)); k != nil {
			ae.Kind = k
		}
		if strings.TrimSpace(ae.Message) == "" {
			ae.Message = "stream error"
		}
		return provider.Classify(ae)
	}
	return nil
}

// Close implements provider.StreamReader.
func (r *respStreamReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.body.Close()
}

// watchBody closes body if ctx is cancelled while a read is blocked, so a
// stalled connection honors the caller's context. The returned func stops
// the watcher and must be called once the read returns.
func watchBody(ctx context.Context, body io.Closer) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = body.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}
