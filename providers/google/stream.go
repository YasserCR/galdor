package google

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Stream implements provider.Provider. It calls streamGenerateContent
// with alt=sse so the response is server-sent events; each frame is a
// generateResponse-shaped JSON object describing the latest candidate
// delta plus (on the terminal frame) finishReason and usageMetadata.
func (p *Provider) Stream(ctx context.Context, req provider.Request) (provider.StreamReader, error) {
	if err := p.Capabilities().ValidateRequest(req); err != nil {
		return nil, err
	}
	wire, err := buildRequest(req)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}

	httpReq, err := p.newRequest(ctx, http.MethodPost, modelPath(req.Model, "streamGenerateContent")+"?alt=sse", bytes.NewReader(body))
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
	}, nil
}

// streamReader is the StreamReader returned by Stream.
//
// pending is a small FIFO drained before the next SSE frame is read; a
// single frame can fan out into MessageStart + one or more content/tool
// deltas.
type streamReader struct {
	body       io.ReadCloser
	scanner    *sseScanner
	model      string
	usage      schema.Usage
	stopReason schema.StopReason
	calledTool bool // a function call was streamed
	started    bool
	stopped    bool
	closed     bool
	pending    []provider.Event

	// reasoning accumulates streamed thought-summary parts so they can
	// ride the terminal MessageStop as a thinking part; the live stream
	// stays clean (thought parts are not forwarded as content).
	reasoning strings.Builder

	// parts keeps every streamed part, consecutive text joined, and
	// grounding and urlContext the latest metadata. When the reply holds
	// built-in tool parts or metadata, the terminal message is rebuilt
	// from them as a non-streamed reply's would be.
	parts      []wirePart
	grounding  *wireGrounding
	urlContext *wireURLContext
}

// keep records a streamed part, joining text to the text before it.
func (r *streamReader) keep(p wirePart) {
	if p.Text != "" && p.FunctionCall == nil && p.raw != nil {
		if n := len(r.parts); n > 0 {
			last := &r.parts[n-1]
			if last.Text != "" && last.Thought == p.Thought && last.FunctionCall == nil {
				last.Text += p.Text
				return
			}
		}
		r.parts = append(r.parts, wirePart{Text: p.Text, Thought: p.Thought})
		return
	}
	if p.Text == "" && p.FunctionCall == nil && p.ExecutableCode == nil && p.CodeExecutionResult == nil &&
		p.ToolCall == nil && p.ToolResponse == nil {
		return
	}
	r.parts = append(r.parts, p)
}

// position is the place of the function call just kept among the
// content parts and calls the terminal message will hold, as
// candidateMessage counts them.
func (r *streamReader) position() int {
	n := 0
	for _, p := range r.parts[:len(r.parts)-1] {
		if _, ok := builtinPart(p); ok || p.FunctionCall != nil || p.Text != "" {
			n++
		}
	}
	return n
}

// structured reports whether the reply holds built-in tool parts or
// grounding metadata.
func (r *streamReader) structured() bool {
	if r.grounding != nil || r.urlContext != nil {
		return true
	}
	for _, p := range r.parts {
		if p.ExecutableCode != nil || p.CodeExecutionResult != nil || p.ToolCall != nil || p.ToolResponse != nil {
			return true
		}
	}
	return false
}

// stopMessage builds the terminal assistant Message carrying any
// accumulated reasoning, or nil when none was streamed.
func (r *streamReader) stopMessage() *schema.Message {
	if r.structured() {
		msg := candidateMessage(r.parts, r.grounding, r.urlContext)
		msg.ToolCalls = nil // they rode the tool call deltas
		return &msg
	}
	if r.reasoning.Len() == 0 {
		return nil
	}
	return &schema.Message{
		Role:    schema.RoleAssistant,
		Content: []schema.ContentPart{schema.ThinkingPart(r.reasoning.String())},
	}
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
		if len(r.pending) > 0 {
			ev := r.pending[0]
			r.pending = r.pending[1:]
			return ev, nil
		}

		stop := r.watchCtx(ctx)
		line, ok, err := r.scanner.nextLine()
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
			// A 2xx that carried no stream at all is a failure with the
			// body in it, not an empty answer.
			if body, none := r.scanner.noStream(); none && !r.stopped {
				r.stopped = true
				return provider.Event{}, noStreamError(body)
			}
			// Gemini's SSE stream has no [DONE] sentinel; the connection
			// just closes once the final frame is sent. Synthesize the
			// terminal MessageStop from accumulated state if we haven't
			// already.
			if !r.stopped {
				r.stopped = true
				return provider.Event{
					Type:       provider.EventMessageStop,
					StopReason: toolAwareStop(r.stopReason, r.calledTool),
					Usage:      r.usage,
					Model:      r.model,
					Message:    r.stopMessage(),
				}, nil
			}
			return provider.Event{}, io.EOF
		}

		var frame generateResponse
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			// Skip malformed lines without surfacing transport hiccups.
			continue
		}
		// Surface an in-stream error frame instead of letting the stream
		// end with a synthesized (apparently successful) MessageStop.
		if frame.Error != nil {
			return provider.Event{}, classifyStreamError(frame.Error)
		}
		// A prompt blocked by Gemini's safety filter arrives as a frame
		// with no candidates and a blockReason; mirror Generate and fail
		// instead of silently terminating.
		if len(frame.Candidates) == 0 && frame.PromptFeedback != nil && frame.PromptFeedback.BlockReason != "" {
			return provider.Event{}, &provider.APIError{
				Provider: providerName,
				Kind:     provider.ErrInvalidRequest,
				Message:  "prompt blocked by safety filter: " + frame.PromptFeedback.BlockReason,
			}
		}
		r.handleFrame(&frame)
	}
}

// watchCtx starts a goroutine that closes the response body if ctx is
// cancelled, unblocking a Scan() stuck on a slow/idle connection so the
// per-call ctx is honored mid-read (not just between frames). The returned
// func stops the watcher and must be called once the read returns.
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

// handleFrame maps a single decoded Gemini streaming frame into 0..N
// events appended to r.pending.
func (r *streamReader) handleFrame(f *generateResponse) {
	if f.ModelVersion != "" {
		r.model = f.ModelVersion
	}
	if f.UsageMetadata.PromptTokenCount > 0 || f.UsageMetadata.CandidatesTokenCount > 0 ||
		f.UsageMetadata.CachedContentTokenCount > 0 || f.UsageMetadata.ThoughtsTokenCount > 0 {
		r.usage = usageFromWire(f.UsageMetadata)
	}

	if !r.started {
		r.started = true
		r.pending = append(r.pending, provider.Event{
			Type:       provider.EventMessageStart,
			Model:      r.model,
			ResponseID: f.ResponseID,
		})
	}

	if len(f.Candidates) == 0 {
		return
	}
	c := f.Candidates[0]
	if c.GroundingMetadata != nil {
		r.grounding = c.GroundingMetadata
	}
	if c.URLContextMetadata != nil {
		r.urlContext = c.URLContextMetadata
	}
	for _, p := range c.Content.Parts {
		r.keep(p)
		switch {
		case p.FunctionCall != nil:
			r.calledTool = true
			id := synthToolID(p.FunctionCall.Name, r.position())
			r.pending = append(r.pending, provider.Event{
				Type: provider.EventToolCallDelta,
				ToolCallDelta: &provider.ToolCallDelta{
					ID:             id,
					Name:           p.FunctionCall.Name,
					ArgumentsDelta: string(p.FunctionCall.Args),
					Signature:      p.ThoughtSignature,
				},
			})
		case p.Thought && p.Text != "":
			// Accumulate reasoning; do not forward it on the live stream.
			r.reasoning.WriteString(p.Text)
		case p.Text != "":
			r.pending = append(r.pending, provider.Event{
				Type:         provider.EventContentDelta,
				ContentDelta: p.Text,
			})
		}
	}
	if c.FinishReason != "" {
		r.stopReason = normalizeFinishReason(c.FinishReason)
	}
}

// sseScanner is a minimal SSE parser; Gemini uses one `data: <json>`
// frame per chunk separated by blank lines. event: headers are not used
// by Gemini but are accepted defensively.
type sseScanner struct {
	s *bufio.Scanner

	// frames counts the data: frames seen; stray keeps the start of what
	// arrived that was not SSE at all, so a 2xx body that is a plain JSON
	// reply or an error envelope fails with the body in the message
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
		return fmt.Errorf("google: the endpoint answered without a stream and with an empty body")
	}
	return fmt.Errorf("google: the endpoint answered without a stream: %s", body)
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

// nextLine returns the next `data:` payload as a string. Multi-line
// data: payloads are joined with '\n'. Returns ok=false with err=nil at
// EOF.
func (s *sseScanner) nextLine() (string, bool, error) {
	var buf bytes.Buffer
	collected := false
	for s.s.Scan() {
		line := s.s.Text()
		if line == "" {
			if collected {
				return buf.String(), true, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			if collected {
				buf.WriteByte('\n')
			}
			buf.WriteString(line[len("data: "):])
			collected = true
			s.frames++
			continue
		}
		if strings.HasPrefix(line, "data:") {
			if collected {
				buf.WriteByte('\n')
			}
			buf.WriteString(strings.TrimPrefix(line, "data:"))
			collected = true
			s.frames++
			continue
		}
		if strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
			continue
		}
		s.keepStray(line)
	}
	if err := s.s.Err(); err != nil {
		return "", false, fmt.Errorf("sse scan: %w", err)
	}
	if collected {
		return buf.String(), true, nil
	}
	return "", false, nil
}
