package deepseek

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

// Stream implements provider.Provider.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (provider.StreamReader, error) {
	if err := p.Capabilities().ValidateRequest(req); err != nil {
		return nil, err
	}
	wire, err := buildRequest(req, true)
	if err != nil {
		return nil, err
	}
	sr, err := p.openStream(ctx, wire)
	if err != nil {
		return nil, err
	}
	if !delegatesSearch(req) {
		return sr, nil
	}
	sr.hide = searchFuncName
	return &searchStream{p: p, req: req, wire: wire, cur: sr}, nil
}

func (p *Provider) openStream(ctx context.Context, wire *chatRequest) (*streamReader, error) {
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	httpReq, err := p.newRequest(ctx, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("accept", "text/event-stream")
	resp, err := p.httpClient.Do(httpReq) //nolint:bodyclose // closed by streamReader.Close
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, normalizeHTTPError(resp)
	}
	return &streamReader{body: resp.Body, scanner: newSSEScanner(resp.Body), calls: map[int]string{}}, nil
}

// streamReader decodes DeepSeek's stream. Text and function call
// arguments are forwarded as they arrive; thinking is kept for the
// terminal event, as are the web tool steps and citations, which the
// last chunk carries.
type streamReader struct {
	body    io.ReadCloser
	scanner *sseScanner
	calls   map[int]string // function call ids by index

	// hide names a function whose calls are not forwarded: the search
	// function, which the adapter answers itself.
	hide     string
	order    []int
	names    map[int]string
	argsByIx map[int]*strings.Builder

	model     string
	finish    string
	usage     schema.Usage
	text      strings.Builder
	reasoning strings.Builder
	steps     []json.RawMessage
	notes     json.RawMessage

	started bool
	stopped bool
	closed  bool
	pending []provider.Event
}

// Recv implements provider.StreamReader.
func (r *streamReader) Recv(ctx context.Context) (provider.Event, error) {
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
			if body, none := r.scanner.noStream(); none {
				r.stopped = true
				return provider.Event{}, noStreamError(providerName, body)
			}
			// The connection closed without [DONE]: end with what came.
			return r.stopEvent(), nil
		}
		if line == "[DONE]" {
			return r.stopEvent(), nil
		}
		var c chatChunk
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			continue
		}
		if c.Error != nil {
			// A generation that failed after the stream began.
			r.stopped = true
			return provider.Event{}, provider.Classify(&provider.APIError{
				Provider: providerName, Kind: provider.ErrServer, Message: c.Error.Message,
			})
		}
		r.handle(&c)
	}
}

func (r *streamReader) handle(c *chatChunk) {
	if c.Model != "" {
		r.model = c.Model
	}
	if !r.started {
		r.started = true
		r.pending = append(r.pending, provider.Event{Type: provider.EventMessageStart, Model: c.Model, ResponseID: c.ID})
	}
	if c.Usage != nil {
		r.usage = usageFromWire(*c.Usage)
	}
	for _, ch := range c.Choices {
		d := ch.Delta
		if d.ReasoningContent != "" {
			r.reasoning.WriteString(d.ReasoningContent)
		}
		if d.Content != "" {
			r.text.WriteString(d.Content)
			r.pending = append(r.pending, provider.Event{Type: provider.EventContentDelta, ContentDelta: d.Content})
		}
		for _, tc := range d.ToolCalls {
			idx := 0
			if tc.Index != nil {
				idx = *tc.Index
			}
			id, seen := r.calls[idx]
			if !seen {
				id = tc.ID
				if id == "" {
					id = fmt.Sprintf("call_%d", idx)
				}
				r.calls[idx] = id
				r.order = append(r.order, idx)
			}
			r.keepCall(idx, tc.Function)
			if r.hide != "" && r.names[idx] == r.hide {
				continue
			}
			r.pending = append(r.pending, provider.Event{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{
				ID: id, Name: tc.Function.Name, ArgumentsDelta: tc.Function.Arguments,
			}})
		}
		if len(d.ServerToolCalls) > 0 {
			r.steps = d.ServerToolCalls
		}
		if len(d.Annotations) > 0 {
			r.notes = d.Annotations
		}
		if ch.FinishReason != "" {
			r.finish = ch.FinishReason
		}
	}
}

// stopEvent is the terminal event. Its message holds the thinking and,
// when the reply ran web tools or cites sources, the whole reply's
// content as a non-streamed reply's would be.
func (r *streamReader) stopEvent() provider.Event {
	r.stopped = true
	ev := provider.Event{
		Type:       provider.EventMessageStop,
		StopReason: stopReason(r.finish, len(r.calls) > 0),
		Usage:      r.usage,
		Model:      r.model,
	}
	if len(r.steps) > 0 || len(r.notes) > 0 {
		m := wireMessage{ReasoningContent: r.reasoning.String(), ServerToolCalls: r.steps, Annotations: r.notes}
		if r.text.Len() > 0 {
			m.Content = jsonString(r.text.String())
		}
		msg := messageFromWire(m)
		ev.Message = &msg
	} else if r.reasoning.Len() > 0 {
		ev.Message = &schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{schema.ThinkingPart(r.reasoning.String())}}
	}
	return ev
}

// keepCall accumulates a function call's name and arguments.
func (r *streamReader) keepCall(idx int, f wireFuncCall) {
	if r.names == nil {
		r.names = map[int]string{}
		r.argsByIx = map[int]*strings.Builder{}
	}
	if f.Name != "" {
		r.names[idx] = f.Name
	}
	b := r.argsByIx[idx]
	if b == nil {
		b = &strings.Builder{}
		r.argsByIx[idx] = b
	}
	b.WriteString(f.Arguments)
}

// turn is the streamed reply as a non-streamed reply's message would be.
func (r *streamReader) turn() wireMessage {
	m := wireMessage{
		Role: "assistant", ReasoningContent: r.reasoning.String(),
		ServerToolCalls: r.steps, Annotations: r.notes,
	}
	if r.text.Len() > 0 {
		m.Content = jsonString(r.text.String())
	}
	for _, idx := range r.order {
		args := ""
		if b := r.argsByIx[idx]; b != nil {
			args = b.String()
		}
		m.ToolCalls = append(m.ToolCalls, wireToolCall{
			ID: r.calls[idx], Type: "function", Function: wireFuncCall{Name: r.names[idx], Arguments: args},
		})
	}
	return m
}

// Close implements provider.StreamReader.
func (r *streamReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.body.Close()
}

// watchBody closes body if ctx is cancelled while a read is blocked.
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

// searchStream streams a reply whose web search runs through the search
// function (see delegate.go). Each turn streams as it comes; when a turn
// ends calling the search function, the searches run and the next turn
// streams on. The reply has one start event and one stop event.
type searchStream struct {
	p    *Provider
	req  provider.Request
	wire *chatRequest
	cur  *streamReader

	parts   []schema.ContentPart
	usage   schema.Usage
	round   int
	started bool
	done    bool
}

// Recv implements provider.StreamReader.
func (s *searchStream) Recv(ctx context.Context) (provider.Event, error) {
	for {
		if s.done {
			return provider.Event{}, io.EOF
		}
		ev, err := s.cur.Recv(ctx)
		if err != nil {
			s.done = true
			return ev, err
		}
		switch ev.Type {
		case provider.EventMessageStart:
			if s.started {
				continue
			}
			s.started = true
			return ev, nil
		case provider.EventMessageStop:
			final, err := s.endTurn(ctx, ev)
			if err != nil {
				s.done = true
				return provider.Event{}, err
			}
			if final != nil {
				s.done = true
				return *final, nil
			}
		default:
			return ev, nil
		}
	}
}

// endTurn handles the end of one turn: it returns the reply's stop
// event, or nil once the next turn streams.
func (s *searchStream) endTurn(ctx context.Context, ev provider.Event) (*provider.Event, error) {
	s.round++
	s.usage = s.usage.Add(ev.Usage)
	msg := s.cur.turn()
	search, others := splitSearchCalls(msg.ToolCalls)
	if len(search) == 0 {
		if len(s.parts) > 0 {
			msg.ToolCalls = nil
			full := schema.Message{Role: schema.RoleAssistant, Content: append(s.parts, messageFromWire(msg).Content...)}
			ev.Message = &full
		}
		ev.Usage = s.usage
		return &ev, nil
	}
	rec, parts, u, err := s.p.runRound(ctx, s.req, msg, search, s.round)
	if err != nil {
		return nil, err
	}
	s.usage = s.usage.Add(u)
	s.parts = append(s.parts, parts...)
	if len(others) > 0 {
		ev.Message = &schema.Message{Role: schema.RoleAssistant, Content: s.parts}
		ev.StopReason = schema.StopReasonToolUse
		ev.Usage = s.usage
		return &ev, nil
	}
	continueAfterRound(s.wire, rec)
	_ = s.cur.Close()
	next, err := s.p.openStream(ctx, s.wire)
	if err != nil {
		return nil, err
	}
	next.hide = searchFuncName
	s.cur = next
	return nil, nil
}

// Close implements provider.StreamReader.
func (s *searchStream) Close() error {
	s.done = true
	return s.cur.Close()
}
