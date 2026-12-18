package agui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// maxBody caps a request body.
const maxBody = 8 << 20

// InterruptReasonApproval is the reason given on interrupts that ask the
// client to approve a tool call.
const InterruptReasonApproval = "tool_approval"

// Config configures a Handler.
type Config struct {
	// Agent configures the agent each run uses. Its Tools run on the
	// server; tools the client sends with a run are added as
	// agent.Config.ClientTools. Its OnStream is replaced.
	Agent agent.Config

	// System holds system prompts placed before the conversation the
	// client sends. Optional.
	System []string

	// ExposeErrors sends the error text of a failed run to the client
	// in RUN_ERROR. By default the client gets a generic message and
	// the details go to Logger only, since errors can carry internal
	// details.
	ExposeErrors bool

	// Logger receives failed runs. Optional.
	Logger *slog.Logger
}

// Handler serves the AG-UI protocol over HTTP with server-sent events.
// Mount it at any path; each POST runs the agent once and streams the
// run's events back.
type Handler struct {
	cfg Config
}

// NewHandler checks cfg and returns a Handler.
func NewHandler(cfg Config) (*Handler, error) {
	// Build the agent once to surface configuration errors early.
	if _, err := agent.NewReAct(cfg.Agent); err != nil {
		return nil, err
	}
	return &Handler{cfg: cfg}, nil
}

type inputKey struct{}

// InputFromContext returns the run input of the request a tool is
// running for, so tools can read the client's state and forwarded
// properties.
func InputFromContext(ctx context.Context) (*RunAgentInput, bool) {
	in, ok := ctx.Value(inputKey{}).(*RunAgentInput)
	return in, ok
}

// ServeHTTP runs the agent for one RunAgentInput.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(strings.ToLower(ct), "application/json") {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	var in RunAgentInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&in); err != nil {
		http.Error(w, "invalid RunAgentInput: "+err.Error(), http.StatusBadRequest)
		return
	}
	if in.ThreadID == "" || in.RunID == "" {
		http.Error(w, "threadId and runId are required", http.StatusBadRequest)
		return
	}
	if v := in.ProtocolVersion; v != "" && v != "1" && !strings.HasPrefix(v, "1.") {
		http.Error(w, "unsupported protocolVersion "+v, http.StatusBadRequest)
		return
	}
	msgs, err := h.conversation(&in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	approvals, err := approvalsFrom(in.Resume)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cfg := h.cfg.Agent
	cfg.ClientTools = append([]schema.ToolDef(nil), cfg.ClientTools...)
	for _, t := range in.Tools {
		params := t.Parameters
		if len(params) == 0 || string(params) == "null" {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		cfg.ClientTools = append(cfg.ClientTools, schema.ToolDef{Name: t.Name, Description: t.Description, Schema: params})
	}

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	s := &stream{w: w, flusher: flusher}
	s.emit(Event{Type: EventRunStarted, ThreadID: in.ThreadID, RunID: in.RunID, ParentRunID: in.ParentRunID, ProtocolVersion: ProtocolVersion})

	cfg.OnStream = s.onStream
	runner, err := agent.NewReAct(cfg)
	if err != nil {
		h.fail(s, err)
		return
	}
	ctx := context.WithValue(r.Context(), inputKey{}, &in)
	state := agent.State{Messages: msgs, Approvals: approvals}
	seen, iterations := len(msgs), 0
	final, err := runner.InvokeWith(ctx, state, graph.RunOptions[agent.State]{
		RunID: in.RunID,
		Hooks: graph.Hooks[agent.State]{
			AfterNode: func(_ context.Context, _ string, node string, _ int, st agent.State, nodeErr error) {
				if nodeErr != nil {
					return
				}
				switch {
				case node == "model" && st.Iterations > iterations:
					// Each model call appends one reply and counts one
					// iteration; a paused turn makes several in one node.
					// The node may also have compacted the history, so
					// only those trailing replies are known to be new.
					n := min(st.Iterations-iterations, len(st.Messages))
					iterations = st.Iterations
					for _, m := range st.Messages[len(st.Messages)-n:] {
						s.assistant(m)
					}
				case node == "tools" && seen <= len(st.Messages):
					for _, m := range st.Messages[seen:] {
						if m.Role == schema.RoleTool {
							s.emit(Event{Type: EventToolCallResult, MessageID: uuid.NewString(), ToolCallID: m.ToolCallID, Content: strp(m.Text()), Role: "tool"})
						}
					}
				}
				seen = len(st.Messages)
			},
		},
	})
	s.closeOpen()
	switch {
	case errors.Is(err, graph.ErrInterrupted):
		s.finish(&in, final, interruptOutcome(final, cfg.NeedsApproval))
	case err != nil:
		if ctx.Err() != nil {
			return // the client went away; nobody is listening
		}
		h.fail(s, err)
	default:
		// Calls left for the client to run. A run stopped by the
		// iteration cap can also leave server calls unanswered; those
		// are not the client's to run.
		client := map[string]bool{}
		for _, d := range cfg.ClientTools {
			client[d.Name] = true
		}
		var out *Outcome
		for _, c := range final.PendingToolCalls() {
			if !client[c.Name] {
				continue
			}
			if out == nil {
				out = &Outcome{Type: "success"}
			}
			out.PendingToolCallIDs = append(out.PendingToolCallIDs, c.ID)
		}
		s.finish(&in, final, out)
	}
}

func (h *Handler) fail(s *stream, err error) {
	if h.cfg.Logger != nil {
		h.cfg.Logger.Error("agui: run failed", "error", err)
	}
	msg := "the agent run failed"
	if h.cfg.ExposeErrors {
		msg = err.Error()
	}
	s.emit(Event{Type: EventRunError, Message: msg, Code: errorCode(err)})
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, agent.ErrApprovalPending):
		return "approval_pending"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, graph.ErrMaxSteps):
		return "max_steps"
	}
	return "agent_error"
}

// interruptOutcome turns an approval pause into interrupts, one per call
// waiting for a decision.
func interruptOutcome(st agent.State, needs func(schema.ToolCall) bool) *Outcome {
	out := &Outcome{Type: "interrupt"}
	for _, c := range st.PendingToolCalls() {
		if _, decided := st.Approvals[c.ID]; decided || (needs != nil && !needs(c)) {
			continue
		}
		out.Interrupts = append(out.Interrupts, Interrupt{
			ID:         c.ID,
			Reason:     InterruptReasonApproval,
			Message:    "Approve the call to " + c.Name + "?",
			ToolCallID: c.ID,
			ResponseSchema: json.RawMessage(`{"type":"object","properties":{` +
				`"approved":{"type":"boolean"},"reason":{"type":"string"}},"required":["approved"]}`),
		})
	}
	return out
}

// approvalsFrom reads tool approvals from resume entries: resolved
// approves unless the payload says {"approved": false}; cancelled
// denies.
func approvalsFrom(entries []ResumeEntry) (map[string]agent.Approval, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := map[string]agent.Approval{}
	for _, e := range entries {
		if e.InterruptID == "" {
			return nil, errors.New("resume entry without interruptId")
		}
		var p struct {
			Approved *bool  `json:"approved"`
			Reason   string `json:"reason"`
		}
		if len(e.Payload) > 0 && string(e.Payload) != "null" {
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				return nil, fmt.Errorf("resume payload for %s: %w", e.InterruptID, err)
			}
		}
		switch e.Status {
		case "resolved":
			out[e.InterruptID] = agent.Approval{Approved: p.Approved == nil || *p.Approved, Reason: p.Reason}
		case "cancelled":
			out[e.InterruptID] = agent.Approval{Reason: p.Reason}
		default:
			return nil, fmt.Errorf("resume status %q is not resolved or cancelled", e.Status)
		}
	}
	return out, nil
}

// conversation converts the client's messages, context and the
// configured system prompts into the agent's conversation.
func (h *Handler) conversation(in *RunAgentInput) ([]schema.Message, error) {
	var out []schema.Message
	for _, s := range h.cfg.System {
		if s != "" {
			out = append(out, schema.SystemMessage(s))
		}
	}
	if len(in.Context) > 0 {
		var b strings.Builder
		b.WriteString("Context from the application:")
		for _, c := range in.Context {
			fmt.Fprintf(&b, "\n- %s: %s", c.Description, c.Value)
		}
		out = append(out, schema.SystemMessage(b.String()))
	}
	for i, m := range in.Messages {
		msg, keep, err := toSchema(m)
		if err != nil {
			return nil, fmt.Errorf("message %d: %w", i, err)
		}
		if keep {
			out = append(out, msg)
		}
	}
	return out, nil
}

func toSchema(m Message) (schema.Message, bool, error) {
	switch m.Role {
	case "activity", "reasoning":
		// Activity messages are UI state; reasoning cannot be replayed
		// to a model without the provider's signature.
		return schema.Message{}, false, nil
	case "system", "developer":
		var text string
		if err := json.Unmarshal(m.Content, &text); err != nil {
			return schema.Message{}, false, fmt.Errorf("%s content must be a string", m.Role)
		}
		return schema.SystemMessage(text), true, nil
	case "user":
		parts, err := contentParts(m.Content)
		if err != nil {
			return schema.Message{}, false, err
		}
		return schema.Message{Role: schema.RoleUser, Content: parts, Name: m.Name}, true, nil
	case "assistant":
		msg := schema.Message{Role: schema.RoleAssistant}
		if len(m.Content) > 0 && string(m.Content) != "null" {
			var text string
			if err := json.Unmarshal(m.Content, &text); err != nil {
				return schema.Message{}, false, errors.New("assistant content must be a string")
			}
			if text != "" {
				msg.Content = []schema.ContentPart{schema.TextPart(text)}
			}
		}
		for _, c := range m.ToolCalls {
			if c.ID == "" || c.Function.Name == "" {
				return schema.Message{}, false, errors.New("tool call without id or name")
			}
			args := json.RawMessage(c.Function.Arguments)
			if !json.Valid(args) {
				args = json.RawMessage(`{}`)
			}
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: args})
		}
		return msg, true, nil
	case "tool":
		if m.ToolCallID == "" {
			return schema.Message{}, false, errors.New("tool message without toolCallId")
		}
		parts, err := contentParts(m.Content)
		if err != nil {
			return schema.Message{}, false, err
		}
		text := schema.Message{Content: parts}.Text()
		if m.Error != "" {
			text = strings.TrimSpace("error: " + m.Error + "\n" + text)
		}
		return schema.ToolResultMessage(m.ToolCallID, text), true, nil
	}
	return schema.Message{}, false, fmt.Errorf("unknown role %q", m.Role)
}

func contentParts(raw json.RawMessage) ([]schema.ContentPart, error) {
	text, parts, err := decodeContent(raw)
	if err != nil {
		return nil, err
	}
	if parts == nil {
		return []schema.ContentPart{schema.TextPart(text)}, nil
	}
	out := make([]schema.ContentPart, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, schema.TextPart(p.Text))
		case "image":
			if p.Source.Type == "url" {
				out = append(out, schema.ImagePartURL(p.Source.Value))
				continue
			}
			data, err := base64.StdEncoding.DecodeString(p.Source.Value)
			if err != nil {
				return nil, errors.New("image data is not valid base64")
			}
			out = append(out, schema.ImagePartData(data, p.Source.MimeType))
		}
	}
	return out, nil
}

// stream writes events and tracks which messages and tool calls are
// open. It is used from the request goroutine only: the agent runs its
// model calls and hooks on the goroutine that invoked it.
type stream struct {
	w       http.ResponseWriter
	flusher http.Flusher

	textID    string          // open text message, if any
	toolOpen  map[string]bool // tool calls opened while streaming
	toolOrder []string
	parentID  string // message id the current model call's events use
	streamed  int    // replies streamed and not yet passed to assistant
}

func (s *stream) emit(ev Event) {
	ev.Timestamp = time.Now().UnixMilli()
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", b)
	if s.flusher != nil {
		s.flusher.Flush()
	}
}

func strp(s string) *string { return &s }

// onStream maps provider stream events to text and tool-call events.
func (s *stream) onStream(ev provider.Event) {
	switch ev.Type {
	case provider.EventMessageStart:
		s.parentID = uuid.NewString()
		s.streamed++
	case provider.EventContentDelta:
		if ev.ContentDelta == "" {
			return
		}
		if s.textID == "" {
			s.textID = s.messageID()
			s.emit(Event{Type: EventTextMessageStart, MessageID: s.textID, Role: "assistant"})
		}
		s.emit(Event{Type: EventTextMessageContent, MessageID: s.textID, Delta: strp(ev.ContentDelta)})
	case provider.EventToolCallDelta:
		d := ev.ToolCallDelta
		if d == nil || d.ID == "" {
			return
		}
		if s.toolOpen == nil {
			s.toolOpen = map[string]bool{}
		}
		if !s.toolOpen[d.ID] {
			s.toolOpen[d.ID] = true
			s.toolOrder = append(s.toolOrder, d.ID)
			s.emit(Event{Type: EventToolCallStart, ToolCallID: d.ID, ToolCallName: d.Name, ParentMessageID: s.messageID()})
		}
		if d.ArgumentsDelta != "" {
			s.emit(Event{Type: EventToolCallArgs, ToolCallID: d.ID, Delta: strp(d.ArgumentsDelta)})
		}
	case provider.EventMessageStop:
		s.closeOpen()
	}
}

func (s *stream) messageID() string {
	if s.parentID == "" {
		s.parentID = uuid.NewString()
	}
	return s.parentID
}

// closeOpen ends the text message and tool calls left open.
func (s *stream) closeOpen() {
	if s.textID != "" {
		s.emit(Event{Type: EventTextMessageEnd, MessageID: s.textID})
		s.textID = ""
	}
	for _, id := range s.toolOrder {
		s.emit(Event{Type: EventToolCallEnd, ToolCallID: id})
	}
	s.toolOpen, s.toolOrder = nil, nil
}

// assistant handles a new assistant reply: a streamed one is already
// out, any other is sent whole.
func (s *stream) assistant(m schema.Message) {
	if s.streamed > 0 {
		s.streamed--
		s.parentID = ""
		return
	}
	s.replay(m)
}

// replay emits a whole assistant message that was not streamed.
func (s *stream) replay(m schema.Message) {
	id := uuid.NewString()
	var reasoning strings.Builder
	for _, p := range m.Content {
		if p.Type == schema.ContentTypeThinking {
			reasoning.WriteString(p.Text)
		}
	}
	if r := reasoning.String(); r != "" {
		rid := uuid.NewString()
		s.emit(Event{Type: EventReasoningStart, MessageID: rid})
		s.emit(Event{Type: EventReasoningMsgStart, MessageID: rid, Role: "reasoning"})
		s.emit(Event{Type: EventReasoningMsgDelta, MessageID: rid, Delta: strp(r)})
		s.emit(Event{Type: EventReasoningMsgEnd, MessageID: rid})
		s.emit(Event{Type: EventReasoningEnd, MessageID: rid})
	}
	if text := m.Text(); text != "" {
		s.emit(Event{Type: EventTextMessageStart, MessageID: id, Role: "assistant"})
		s.emit(Event{Type: EventTextMessageContent, MessageID: id, Delta: strp(text)})
		s.emit(Event{Type: EventTextMessageEnd, MessageID: id})
	}
	for _, c := range m.ToolCalls {
		s.emit(Event{Type: EventToolCallStart, ToolCallID: c.ID, ToolCallName: c.Name, ParentMessageID: id})
		if len(c.Arguments) > 0 {
			s.emit(Event{Type: EventToolCallArgs, ToolCallID: c.ID, Delta: strp(string(c.Arguments))})
		}
		s.emit(Event{Type: EventToolCallEnd, ToolCallID: c.ID})
	}
}

func (s *stream) finish(in *RunAgentInput, st agent.State, out *Outcome) {
	ev := Event{Type: EventRunFinished, ThreadID: in.ThreadID, RunID: in.RunID, Outcome: out}
	if u := st.Usage; u.Total() > 0 {
		ev.Usage = []TokenUsage{{
			InputTokens:           u.InputTokens,
			OutputTokens:          u.OutputTokens,
			TotalTokens:           u.Total(),
			ReasoningTokens:       u.ReasoningTokens,
			CachedInputTokens:     u.CacheReadTokens,
			CacheWriteInputTokens: u.CacheCreationTokens,
		}}
	}
	s.emit(ev)
}
