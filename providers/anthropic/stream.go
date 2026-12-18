package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Stream implements provider.Provider. It opens a server-sent-events
// connection to /v1/messages and returns a StreamReader that decodes
// Anthropic event types into galdor provider.Event values.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (provider.StreamReader, error) {
	if err := p.Capabilities().ValidateRequest(req); err != nil {
		return nil, err
	}
	wire, err := buildRequest(req, true)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}

	httpReq, err := p.newRequest(ctx, http.MethodPost, "/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("accept", "text/event-stream")

	// Body ownership transfers to streamReader, whose Close() closes it.
	// bodyclose can't trace that, so the linter is suppressed here.
	resp, err := p.httpClient.Do(httpReq) //nolint:bodyclose // closed by streamReader.Close
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, normalizeHTTPError(resp)
	}

	return &streamReader{
		body:    resp.Body,
		scanner: newSSEScanner(resp.Body),
		blocks:  map[int]*blockState{},
		kinds:   wire.kinds,
	}, nil
}

// streamReader is the StreamReader returned by Stream.
type streamReader struct {
	body    io.ReadCloser
	scanner *sseScanner
	blocks  map[int]*blockState // by content_block index
	model   string
	usage   schema.Usage
	stopped bool
	closed  bool

	// kinds maps the request's server tools to their kinds; container is
	// the code execution sandbox the response used.
	kinds     map[string]schema.ProviderToolKind
	container string
}

// stopMessage builds the terminal assistant Message carrying the turn's
// thinking blocks, or nil when none was streamed. The text itself rides the
// content deltas, so this message holds only thinking parts. Each block
// stays a separate part with its own signature, in wire order: the API
// verifies every signature when the turn is sent back, so blocks can't be
// merged. A signed block is kept even when its text is empty, which is
// what models that omit the thinking text by default stream.
func (r *streamReader) stopMessage() *schema.Message {
	if r.structured() {
		return r.fullMessage()
	}
	idx := make([]int, 0, len(r.blocks))
	for i, b := range r.blocks {
		if b.kind == "thinking" || b.kind == "redacted_thinking" {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return nil
	}
	sort.Ints(idx)
	msg := &schema.Message{Role: schema.RoleAssistant}
	for _, i := range idx {
		b := r.blocks[i]
		switch {
		case b.kind == "redacted_thinking" && b.data != "":
			msg.Content = append(msg.Content, schema.ContentPart{
				Type:      schema.ContentTypeRedactedThinking,
				Signature: b.data,
			})
		case b.kind == "thinking" && (b.thinking.Len() > 0 || b.signature.Len() > 0):
			msg.Content = append(msg.Content, schema.ContentPart{
				Type:      schema.ContentTypeThinking,
				Text:      b.thinking.String(),
				Signature: b.signature.String(),
			})
		}
	}
	if len(msg.Content) == 0 {
		return nil
	}
	return msg
}

// blockState tracks the partial state of a single content block as deltas
// arrive. Anthropic streams one block at a time but the index makes the
// association explicit.
type blockState struct {
	kind     string // "text", "tool_use", "thinking" or "redacted_thinking"
	toolID   string
	toolName string

	// thinking and signature accumulate a thinking block's deltas; data is
	// a redacted_thinking block's opaque payload. Thinking is not
	// forwarded on the live stream; it rides the terminal MessageStop.
	thinking  strings.Builder
	signature strings.Builder
	data      string

	// start is the block as content_block_start sent it; text, input and
	// citations accumulate its deltas. They rebuild the whole block when
	// the reply holds server tool blocks or citations, which go back to
	// the API as it sent them.
	start     json.RawMessage
	text      strings.Builder
	input     strings.Builder
	citations []json.RawMessage
}

// structured reports whether the streamed reply holds a server tool
// block or a cited text block.
func (r *streamReader) structured() bool {
	for _, b := range r.blocks {
		if b.kind == "server_tool_use" || isServerToolResult(b.kind) || len(b.citations) > 0 {
			return true
		}
	}
	return false
}

// fullMessage rebuilds every streamed block but client tool calls, which
// the tool call deltas carry, and decodes them as a non-streamed reply's.
func (r *streamReader) fullMessage() *schema.Message {
	idx := make([]int, 0, len(r.blocks))
	for i := range r.blocks {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	blocks := make([]wireContentBlock, 0, len(idx))
	for _, i := range idx {
		if wb, ok := r.blocks[i].rebuild(); ok {
			blocks = append(blocks, wb)
		}
	}
	msg := messageFromWire(blocks, r.kinds, r.container)
	return &msg
}

// rebuild returns the block as a non-streamed reply would hold it.
func (b *blockState) rebuild() (wireContentBlock, bool) {
	switch {
	case b.kind == "text":
		wb := wireContentBlock{Type: "text", Text: b.text.String()}
		if len(b.citations) > 0 {
			wb.Citations, _ = json.Marshal(b.citations)
		}
		return wb, true
	case b.kind == "thinking":
		return wireContentBlock{Type: "thinking", Thinking: b.thinking.String(), Signature: b.signature.String()}, true
	case b.kind == "redacted_thinking":
		return wireContentBlock{Type: "redacted_thinking", Data: b.data}, true
	case b.kind == "server_tool_use" || isServerToolResult(b.kind):
		raw := b.start
		if b.kind == "server_tool_use" && b.input.Len() > 0 && json.Valid([]byte(b.input.String())) {
			var obj map[string]json.RawMessage
			if json.Unmarshal(raw, &obj) != nil {
				return wireContentBlock{}, false
			}
			obj["input"] = json.RawMessage(b.input.String())
			var err error
			if raw, err = json.Marshal(obj); err != nil {
				return wireContentBlock{}, false
			}
		}
		var wb wireContentBlock
		if json.Unmarshal(raw, &wb) != nil {
			return wireContentBlock{}, false
		}
		return wb, true
	}
	return wireContentBlock{}, false
}

// Recv implements provider.StreamReader.
func (r *streamReader) Recv(ctx context.Context) (provider.Event, error) {
	if r.closed {
		return provider.Event{}, io.EOF
	}
	for {
		if err := ctx.Err(); err != nil {
			return provider.Event{}, err
		}
		stop := r.watchCtx(ctx)
		ev, ok, err := r.scanner.next(ctx)
		stop()
		if err != nil {
			// Our own watcher may have closed the body to unblock a stuck
			// read; surface the cancellation, not the resulting read error.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return provider.Event{}, ctxErr
			}
			return provider.Event{}, err
		}
		if !ok {
			// A 2xx that carried no stream at all — a plain message, an
			// error envelope, an HTML page — is a failure with the body
			// in it, not an empty answer.
			if body, none := r.scanner.noStream(); none && !r.stopped {
				r.stopped = true
				return provider.Event{}, noStreamError(body)
			}
			// EOF before a message_delta/message_stop frame — the
			// connection dropped or the response was truncated mid-stream.
			// Synthesize the terminal MessageStop from the accumulated
			// state so consumers that key off EventMessageStop still see
			// the partial usage/model, matching the other adapters.
			if !r.stopped {
				r.stopped = true
				return provider.Event{
					Type:    provider.EventMessageStop,
					Usage:   r.usage,
					Model:   r.model,
					Message: r.stopMessage(),
				}, nil
			}
			return provider.Event{}, io.EOF
		}
		out, emit, err := r.handleEvent(ev)
		if err != nil {
			return provider.Event{}, err
		}
		if emit {
			return out, nil
		}
	}
}

// watchCtx starts a goroutine that closes the response body if ctx is
// cancelled, unblocking a Scan() that is stuck on a slow/idle connection so
// the per-call ctx is honored mid-read (not just between frames). The
// returned func stops the watcher and must be called once the read returns.
func (r *streamReader) watchCtx(ctx context.Context) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = r.body.Close()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// Close implements provider.StreamReader.
func (r *streamReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	return r.body.Close()
}

// handleEvent maps a single decoded SSE frame into either zero or one
// galdor provider.Event. Returning emit=false means "internal state
// updated; ask for the next frame".
func (r *streamReader) handleEvent(ev sseEvent) (provider.Event, bool, error) {
	switch ev.Type {
	case "message_start":
		var p struct {
			Message struct {
				ID        string         `json:"id"`
				Model     string         `json:"model"`
				Usage     wireUsage      `json:"usage"`
				Container *wireContainer `json:"container,omitempty"`
			} `json:"message"`
		}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return provider.Event{}, false, err
		}
		if c := p.Message.Container; c != nil && c.ID != "" {
			r.container = c.ID
		}
		r.model = p.Message.Model
		r.usage = usageFromWire(p.Message.Usage)
		return provider.Event{
			Type:       provider.EventMessageStart,
			Model:      r.model,
			ResponseID: p.Message.ID,
			Usage:      r.usage,
		}, true, nil

	case "content_block_start":
		var p struct {
			Index        int `json:"index"`
			ContentBlock struct {
				Type      string `json:"type"`
				ID        string `json:"id,omitempty"`
				Name      string `json:"name,omitempty"`
				Thinking  string `json:"thinking,omitempty"`
				Signature string `json:"signature,omitempty"`
				Data      string `json:"data,omitempty"`
			} `json:"content_block"`
		}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return provider.Event{}, false, err
		}
		var start struct {
			ContentBlock json.RawMessage `json:"content_block"`
		}
		_ = json.Unmarshal(ev.Data, &start)
		bs := &blockState{
			kind:     p.ContentBlock.Type,
			toolID:   p.ContentBlock.ID,
			toolName: p.ContentBlock.Name,
			data:     p.ContentBlock.Data,
			start:    start.ContentBlock,
		}
		bs.thinking.WriteString(p.ContentBlock.Thinking)
		bs.signature.WriteString(p.ContentBlock.Signature)
		r.blocks[p.Index] = bs
		if p.ContentBlock.Type == "tool_use" {
			// Surface the first delta so consumers see the tool name early.
			return provider.Event{
				Type: provider.EventToolCallDelta,
				ToolCallDelta: &provider.ToolCallDelta{
					ID:   p.ContentBlock.ID,
					Name: p.ContentBlock.Name,
				},
			}, true, nil
		}
		return provider.Event{}, false, nil

	case "content_block_delta":
		var p struct {
			Index int `json:"index"`
			Delta struct {
				Type        string          `json:"type"`
				Text        string          `json:"text,omitempty"`
				PartialJSON string          `json:"partial_json,omitempty"`
				Thinking    string          `json:"thinking,omitempty"`
				Signature   string          `json:"signature,omitempty"`
				Citation    json.RawMessage `json:"citation,omitempty"`
			} `json:"delta"`
		}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return provider.Event{}, false, err
		}
		b := r.blocks[p.Index]
		switch p.Delta.Type {
		case "text_delta":
			if b != nil {
				b.text.WriteString(p.Delta.Text)
			}
			return provider.Event{Type: provider.EventContentDelta, ContentDelta: p.Delta.Text}, true, nil
		case "citations_delta":
			if b != nil && len(p.Delta.Citation) > 0 {
				b.citations = append(b.citations, p.Delta.Citation)
			}
			return provider.Event{}, false, nil
		case "thinking_delta":
			// Accumulate reasoning; do not forward it on the live stream.
			if b != nil {
				b.thinking.WriteString(p.Delta.Thinking)
			}
			return provider.Event{}, false, nil
		case "signature_delta":
			if b != nil {
				b.signature.WriteString(p.Delta.Signature)
			}
			return provider.Event{}, false, nil
		case "input_json_delta":
			if b == nil {
				return provider.Event{}, false, nil
			}
			// A server tool's input is the provider's to run, not a
			// call for the caller: keep it for the terminal message.
			if b.kind != "tool_use" {
				b.input.WriteString(p.Delta.PartialJSON)
				return provider.Event{}, false, nil
			}
			return provider.Event{
				Type: provider.EventToolCallDelta,
				ToolCallDelta: &provider.ToolCallDelta{
					ID:             b.toolID,
					ArgumentsDelta: p.Delta.PartialJSON,
				},
			}, true, nil
		}
		return provider.Event{}, false, nil

	case "content_block_stop":
		return provider.Event{}, false, nil

	case "message_delta":
		var p struct {
			Delta struct {
				StopReason   string         `json:"stop_reason,omitempty"`
				StopSequence string         `json:"stop_sequence,omitempty"`
				Container    *wireContainer `json:"container,omitempty"`
			} `json:"delta"`
			Usage wireUsage `json:"usage"`
		}
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return provider.Event{}, false, err
		}
		// Anthropic reports output tokens here, in addition to the final
		// message_stop. Track the latest so the terminal event has them.
		u := usageFromWire(p.Usage)
		if u.OutputTokens > 0 {
			r.usage.OutputTokens = u.OutputTokens
		}
		if u.InputTokens > 0 {
			r.usage.InputTokens = u.InputTokens
		}
		if u.CacheCreationTokens > 0 {
			r.usage.CacheCreationTokens = u.CacheCreationTokens
		}
		if u.CacheReadTokens > 0 {
			r.usage.CacheReadTokens = u.CacheReadTokens
		}
		if u.WebSearches > 0 {
			r.usage.WebSearches = u.WebSearches
		}
		if c := p.Delta.Container; c != nil && c.ID != "" {
			r.container = c.ID
		}
		if r.stopped || p.Delta.StopReason == "" {
			return provider.Event{}, false, nil
		}
		r.stopped = true
		return provider.Event{
			Type:       provider.EventMessageStop,
			StopReason: normalizeStopReason(p.Delta.StopReason),
			Usage:      r.usage,
			Model:      r.model,
			Message:    r.stopMessage(),
		}, true, nil

	case "message_stop":
		// Terminal sentinel; if message_delta already emitted MessageStop
		// suppress this. Otherwise emit a minimal stop event.
		if r.stopped {
			return provider.Event{}, false, nil
		}
		r.stopped = true
		return provider.Event{
			Type:    provider.EventMessageStop,
			Usage:   r.usage,
			Model:   r.model,
			Message: r.stopMessage(),
		}, true, nil

	case "ping":
		return provider.Event{}, false, nil

	case "error":
		var p struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(ev.Data, &p)
		kind := kindForType(p.Error.Type)
		if kind == nil {
			kind = provider.ErrServer
		}
		return provider.Event{}, false, provider.Classify(&provider.APIError{
			Provider: providerName,
			Kind:     kind,
			Message:  p.Error.Message,
		})

	default:
		// Unknown events are ignored to stay forward-compatible.
		return provider.Event{}, false, nil
	}
}

// sseEvent is a single Server-Sent-Events frame after parsing.
type sseEvent struct {
	Type string
	Data json.RawMessage
}

// sseScanner is a minimal SSE parser. It joins multi-line "data:" payloads
// until a blank line terminates the event and returns one sseEvent at a
// time.
type sseScanner struct {
	s *bufio.Scanner

	// frames counts the SSE lines seen; stray keeps the start of what
	// arrived that was not SSE at all, so a 2xx body that is a plain
	// message or an error envelope fails with the body in the message
	// instead of reading as an empty answer.
	frames int
	stray  strings.Builder
}

// noStream reports whether the body ended without a single SSE frame, and
// what it held instead.
func (s *sseScanner) noStream() (string, bool) {
	if s.frames > 0 {
		return "", false
	}
	return strings.TrimSpace(s.stray.String()), true
}

const strayLimit = 240

func (s *sseScanner) keepStray(line string) {
	if s.stray.Len() >= strayLimit {
		return
	}
	if s.stray.Len() > 0 {
		s.stray.WriteByte(' ')
	}
	room := strayLimit - s.stray.Len()
	if len(line) > room {
		line = line[:room] + "…"
	}
	s.stray.WriteString(line)
}

// noStreamError describes a successful response that was not a stream.
func noStreamError(body string) error {
	if body == "" {
		return fmt.Errorf("anthropic: the endpoint answered without a stream and with an empty body")
	}
	return fmt.Errorf("anthropic: the endpoint answered without a stream: %s", body)
}

// maxSSELine caps one line of the event stream.
const maxSSELine = 64 << 20

func newSSEScanner(r io.Reader) *sseScanner {
	sc := bufio.NewScanner(r)
	// A provider tool result arrives whole in one event (a fetched PDF
	// comes back as base64), so a line may be tens of MiB; the buffer
	// grows only as far as a line needs.
	sc.Buffer(make([]byte, 0, 64*1024), maxSSELine)
	return &sseScanner{s: sc}
}

// next reads the next event. The returned ok=false with err=nil means EOF.
func (s *sseScanner) next(_ context.Context) (sseEvent, bool, error) {
	var (
		eventType string
		data      bytes.Buffer
		started   bool
	)
	for s.s.Scan() {
		line := s.s.Text()
		started = true
		if line == "" {
			if eventType == "" && data.Len() == 0 {
				continue
			}
			return sseEvent{Type: eventType, Data: json.RawMessage(data.Bytes())}, true, nil
		}
		if strings.HasPrefix(line, ":") { // SSE comment / heartbeat
			continue
		}
		switch {
		case strings.HasPrefix(line, "event: "):
			eventType = strings.TrimSpace(line[len("event: "):])
			s.frames++
		case strings.HasPrefix(line, "data: "):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(line[len("data: "):])
			s.frames++
		case strings.HasPrefix(line, "event:"):
			eventType = strings.TrimSpace(line[len("event:"):])
			s.frames++
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(line, "data:"))
			s.frames++
		case strings.HasPrefix(line, "id:"), strings.HasPrefix(line, "retry:"):
		default:
			s.keepStray(line)
		}
	}
	if err := s.s.Err(); err != nil {
		return sseEvent{}, false, fmt.Errorf("sse scan: %w", err)
	}
	if started && (eventType != "" || data.Len() > 0) {
		return sseEvent{Type: eventType, Data: json.RawMessage(data.Bytes())}, true, nil
	}
	return sseEvent{}, false, nil
}
