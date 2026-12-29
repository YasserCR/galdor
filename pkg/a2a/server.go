package a2a

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

// Handler processes one turn of a task. It receives the task in its
// current state, with the client's message already appended to History,
// and changes it: it adds artifacts, appends agent messages, and sets
// the status.
//
// SetStatus, AddArtifact and AppendArtifact also send each change to
// the clients streaming the task. A Handler may instead assign Status
// and Artifacts directly; the changes are then sent when it returns.
//
// A Handler that returns nil without setting a final state (completed,
// failed, canceled, rejected) or an interrupted state (input required,
// auth required) completes the task. Returning an error fails the task
// with the error's text as the status message. The context is canceled
// when a client cancels the task.
type Handler interface {
	Handle(ctx context.Context, t *Task) error
}

// HandlerFunc adapts a plain function to the Handler interface.
type HandlerFunc func(ctx context.Context, t *Task) error

// Handle implements Handler.
func (f HandlerFunc) Handle(ctx context.Context, t *Task) error { return f(ctx, t) }

// Inbound-request and store limits. The server accepts unauthenticated
// network input, so every growth vector is bounded.
const (
	// maxRequestBytes caps the JSON-RPC request body.
	maxRequestBytes = 4 << 20 // 4 MiB
	// maxTaskIDLen caps a client-supplied task or context id.
	maxTaskIDLen = 512
	// defaultMaxTasks bounds the in-memory task store. At the cap a new
	// task evicts the oldest finished task; if every task is still active
	// the send is rejected.
	defaultMaxTasks = 4096
	// subscriberBuffer is how many events a stream may fall behind
	// before the server ends it.
	subscriberBuffer = 256

	defaultPageSize = 50
	maxPageSize     = 100
)

// Server exposes an agent over A2A's JSON-RPC binding. It implements
// http.Handler:
//
//	srv := a2a.NewServer(card, handler)
//	defer srv.Close()
//	http.ListenAndServe(":8080", srv)
//
// GET AgentCardPath serves the card; a POST to any path is a JSON-RPC
// request. Tasks are kept in memory.
type Server struct {
	// ExtendedCard is returned by GetExtendedAgentCard when the card
	// declares capabilities.extendedAgentCard. Authenticate that request
	// in middleware: the server returns the card to any caller.
	ExtendedCard *AgentCard

	// Tracer, when set, runs each JSON-RPC request in a server span that
	// continues the trace named by the request's W3C traceparent header,
	// as a Client with WithTracer sends it. The Handler's context carries
	// the span, so the spans the agent starts join the caller's trace.
	// Set it before the server takes requests.
	Tracer trace.Tracer

	card     AgentCard
	cardJSON []byte
	cardETag string
	handler  Handler
	maxTasks int

	mu     sync.Mutex
	tasks  map[string]*taskEntry
	closed bool
	wg     sync.WaitGroup
}

// taskEntry wraps a stored task. procMu serializes the turns of one task
// and is held while its Handler runs; mu guards the rest and is held only
// briefly, so GetTask reads a task while its Handler runs.
type taskEntry struct {
	procMu sync.Mutex

	mu        sync.Mutex
	task      *Task
	updated   time.Time
	canceled  bool
	cancelRun context.CancelFunc
	subs      map[*subscriber]struct{}
}

// subscriber is one open stream of a task's events.
type subscriber struct {
	ch chan []byte
	// untilIdle ends the stream when the running turn ends, as a
	// SendStreamingMessage stream does.
	untilIdle bool
}

// NewServer returns a Server that publishes card and runs handler for
// every message. A nil handler completes every task.
//
// The card is published with defaults filled in: a JSON-RPC interface
// derived from the deprecated URL field when SupportedInterfaces is
// empty, text/plain input and output modes when none are given, and
// pushNotifications off, since the server does not send them. Streaming
// is served only when card.Capabilities.Streaming is set.
func NewServer(card AgentCard, handler Handler) *Server {
	if handler == nil {
		handler = HandlerFunc(func(_ context.Context, t *Task) error {
			t.Status.State = TaskStateCompleted
			return nil
		})
	}
	s := &Server{
		card:     normalizeCard(card),
		handler:  handler,
		maxTasks: defaultMaxTasks,
		tasks:    map[string]*taskEntry{},
	}
	s.cardJSON, _ = json.Marshal(s.card)
	sum := sha256.Sum256(s.cardJSON)
	s.cardETag = `"` + hex.EncodeToString(sum[:16]) + `"`
	return s
}

func normalizeCard(c AgentCard) AgentCard {
	if len(c.SupportedInterfaces) == 0 && c.URL != "" {
		c.SupportedInterfaces = []AgentInterface{{URL: c.URL, ProtocolBinding: BindingJSONRPC, ProtocolVersion: ProtocolVersion}}
	}
	if c.URL == "" {
		if i, ok := c.Interface(BindingJSONRPC); ok {
			c.URL = i.URL
		}
	}
	if c.SupportedInterfaces == nil {
		c.SupportedInterfaces = []AgentInterface{}
	}
	if len(c.DefaultInputModes) == 0 {
		c.DefaultInputModes = []string{"text/plain"}
	}
	if len(c.DefaultOutputModes) == 0 {
		c.DefaultOutputModes = []string{"text/plain"}
	}
	skills := make([]AgentSkill, len(c.Skills))
	for i, sk := range c.Skills {
		if sk.Tags == nil {
			sk.Tags = []string{}
		}
		skills[i] = sk
	}
	c.Skills = skills
	c.Capabilities.PushNotifications = false
	return c
}

// AgentCard returns the card the server publishes.
func (s *Server) AgentCard() AgentCard { return s.card }

// Close cancels running Handlers, ends open streams and waits for the
// Handlers to return. Requests that would start work fail afterwards.
func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	entries := make([]*taskEntry, 0, len(s.tasks))
	for _, e := range s.tasks {
		entries = append(entries, e)
	}
	s.mu.Unlock()
	for _, e := range entries {
		e.mu.Lock()
		if e.cancelRun != nil {
			e.cancelRun()
		}
		e.closeSubsLocked(false)
		e.mu.Unlock()
	}
	s.wg.Wait()
	return nil
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == AgentCardPath || r.URL.Path == legacyAgentCardPath):
		s.serveAgentCard(w, r)
	case r.Method == http.MethodPost:
		s.serveJSONRPC(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) serveAgentCard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", s.cardETag)
	if r.Header.Get("If-None-Match") == s.cardETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(s.cardJSON)
}

func (s *Server) serveJSONRPC(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	defer func() { _ = r.Body.Close() }()

	var msg rpcMessage
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		writeJSONRPC(w, errReply(nil, &Error{Code: ErrCodeParseError, Message: "Invalid JSON payload"}))
		return
	}
	if msg.JSONRPC != "2.0" || msg.Method == "" {
		writeJSONRPC(w, errReply(msg.ID, &Error{Code: ErrCodeInvalidRequest, Message: "Request payload validation error"}))
		return
	}
	r, span := s.startServerSpan(r, msg.Method)
	defer endSpan(span, nil)
	ctx := r.Context()

	switch msg.Method {
	case MethodTasksSend:
		writeJSONRPC(w, s.legacySend(ctx, msg))
		return
	case MethodTasksGet:
		writeJSONRPC(w, s.legacyGet(msg))
		return
	}

	if f := s.checkServiceParams(r); f != nil {
		writeJSONRPC(w, f.reply(msg.ID))
		return
	}
	var reply rpcMessage
	switch msg.Method {
	case MethodSendMessage:
		reply = s.handleSendMessage(ctx, msg)
	case MethodSendStreamingMessage:
		s.handleSendStreamingMessage(w, r, msg)
		return
	case MethodSubscribeToTask:
		s.handleSubscribeToTask(w, r, msg)
		return
	case MethodGetTask:
		reply = s.handleGetTask(msg)
	case MethodListTasks:
		reply = s.handleListTasks(msg)
	case MethodCancelTask:
		reply = s.handleCancelTask(msg)
	case MethodCreatePushConfig, MethodGetPushConfig, MethodListPushConfigs, MethodDeletePushConfig:
		reply = fail(ErrCodePushNotificationNotSupported, "Push notifications are not supported").reply(msg.ID)
	case MethodGetExtendedAgentCard:
		reply = s.handleGetExtendedAgentCard(msg)
	default:
		reply = errReply(msg.ID, &Error{Code: ErrCodeMethodNotFound, Message: "Method not found"})
	}
	writeJSONRPC(w, reply)
}

// checkServiceParams validates the A2A-Version and A2A-Extensions
// service parameters.
func (s *Server) checkServiceParams(r *http.Request) *failure {
	v := r.Header.Get(HeaderVersion)
	if v == "" {
		v = r.URL.Query().Get(HeaderVersion)
	}
	if v == "" {
		v = "0.3"
	}
	if !sameVersion(v, ProtocolVersion) {
		f := fail(ErrCodeVersionNotSupported, fmt.Sprintf("A2A version %s is not supported", v))
		f.md = map[string]string{"requestedVersion": v, "supportedVersions": ProtocolVersion}
		return f
	}
	declared := map[string]bool{}
	for _, h := range r.Header.Values(HeaderExtensions) {
		for _, u := range strings.Split(h, ",") {
			declared[strings.TrimSpace(u)] = true
		}
	}
	var missing []string
	for _, ext := range s.card.Capabilities.Extensions {
		if ext.Required && !declared[ext.URI] {
			missing = append(missing, ext.URI)
		}
	}
	if len(missing) > 0 {
		f := fail(ErrCodeExtensionSupportRequired, "Required extensions were not declared")
		f.md = map[string]string{"extensions": strings.Join(missing, ",")}
		return f
	}
	return nil
}

// failure is an error answer before it is shaped for the wire.
type failure struct {
	code    int
	message string
	field   string // the offending parameter, for ErrCodeInvalidParams
	md      map[string]string
}

func fail(code int, message string) *failure { return &failure{code: code, message: message} }

func invalid(field, description string) *failure {
	return &failure{code: ErrCodeInvalidParams, message: "Invalid parameters", field: field, md: map[string]string{"description": description}}
}

func notFound(id string) *failure {
	return &failure{code: ErrCodeTaskNotFound, message: "Task not found", md: map[string]string{"taskId": id}}
}

// reply shapes the failure as an A2A 1.0 error: invalid parameters carry
// a google.rpc.BadRequest detail, A2A errors a google.rpc.ErrorInfo.
func (f *failure) reply(id json.RawMessage) rpcMessage {
	e := &Error{Code: f.code, Message: f.message}
	var detail map[string]any
	if f.code == ErrCodeInvalidParams && f.field != "" {
		detail = map[string]any{
			"@type": badRequestType,
			"fieldViolations": []map[string]string{{
				"field": f.field, "description": f.md["description"],
			}},
		}
	} else if reason, ok := errorReasons[f.code]; ok {
		detail = map[string]any{"@type": errorInfoType, "reason": reason, "domain": errorDomain}
		if len(f.md) > 0 {
			detail["metadata"] = f.md
		}
	}
	if detail != nil {
		e.Data, _ = json.Marshal([]any{detail})
	}
	return errReply(id, e)
}

// legacyReply shapes the failure as a pre-1.0 error.
func (f *failure) legacyReply(id json.RawMessage) rpcMessage {
	code := f.code
	if code == ErrCodeUnsupportedOperation {
		code = ErrCodeInvalidTaskState
	}
	e := &Error{Code: code, Message: f.message}
	if d := f.md["description"]; d != "" {
		e.Message = f.message + ": " + d
	}
	if d := f.md["taskId"]; d != "" {
		e.Data, _ = json.Marshal(map[string]string{"detail": d})
	}
	return errReply(id, e)
}

// sendArgs is one incoming message.
type sendArgs struct {
	msg      Message
	metadata map[string]any
	cfg      *SendMessageConfiguration
	// legacy marks tasks/send, whose client names the task, creating it
	// when absent, and may change its session.
	legacy   bool
	legacyID string
}

// begin validates a message and finds or creates its task.
func (s *Server) begin(a *sendArgs) (*taskEntry, bool, *failure) {
	m := &a.msg
	if len(m.Parts) == 0 {
		return nil, false, invalid("message.parts", "At least one part is required")
	}
	if !a.legacy {
		if m.MessageID == "" {
			return nil, false, invalid("message.messageId", "A message id is required")
		}
		if m.Role != RoleUser {
			return nil, false, invalid("message.role", "A client message must have role ROLE_USER")
		}
	}
	if len(m.TaskID) > maxTaskIDLen || len(a.legacyID) > maxTaskIDLen {
		return nil, false, invalid("message.taskId", "The task id is too long")
	}
	if len(m.ContextID) > maxTaskIDLen {
		return nil, false, invalid("message.contextId", "The context id is too long")
	}
	id := m.TaskID
	if a.legacy {
		id = a.legacyID
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false, fail(ErrCodeInternalError, "Server is closed")
	}
	if e, ok := s.tasks[id]; ok && id != "" {
		return e, false, nil
	}
	if id != "" && !a.legacy {
		return nil, false, notFound(id)
	}
	if len(s.tasks) >= s.maxTasks && !s.evictOneLocked() {
		return nil, false, fail(ErrCodeInternalError, "Task store is full")
	}
	if id == "" {
		id = uuid.NewString()
	}
	ctxID := m.ContextID
	if ctxID == "" {
		ctxID = uuid.NewString()
	}
	now := time.Now().UTC()
	e := &taskEntry{
		task: &Task{
			ID: id, ContextID: ctxID,
			Status:   TaskStatus{State: TaskStateSubmitted, Timestamp: now},
			Metadata: copyMap(a.metadata),
		},
		updated: now,
		subs:    map[*subscriber]struct{}{},
	}
	s.tasks[id] = e
	return e, true, nil
}

// start records the message on the task, marks it working, and returns
// the detached copy the Handler runs on. The caller holds e.procMu and,
// on success, owns one s.wg count released when the run ends.
func (s *Server) start(e *taskEntry, a *sendArgs, created bool, base context.Context, subscribe bool) (*Task, context.Context, context.CancelFunc, *subscriber, *failure) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, nil, nil, nil, fail(ErrCodeInternalError, "Server is closed")
	}
	s.wg.Add(1)
	s.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.task
	if t.Status.State.Terminal() {
		s.wg.Done()
		f := fail(ErrCodeUnsupportedOperation, "Task is in a terminal state and accepts no further messages")
		f.md = map[string]string{"taskId": t.ID, "state": string(t.Status.State)}
		return nil, nil, nil, nil, f
	}
	m := a.msg
	if m.ContextID != "" && m.ContextID != t.ContextID {
		if !a.legacy {
			s.wg.Done()
			return nil, nil, nil, nil, invalid("message.contextId", "The context id does not match the task's")
		}
		t.ContextID = m.ContextID
	}
	m.TaskID, m.ContextID = t.ID, t.ContextID
	t.Append(m)
	if !created && len(a.metadata) > 0 {
		if t.Metadata == nil {
			t.Metadata = make(map[string]any, len(a.metadata))
		}
		for k, v := range a.metadata {
			t.Metadata[k] = v
		}
	}
	now := time.Now().UTC()
	t.Status = TaskStatus{State: TaskStateWorking, Timestamp: now}
	e.updated = now
	e.broadcastLocked(StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: t.ID, ContextID: t.ContextID, Status: t.Status}})

	var sub *subscriber
	if subscribe {
		sub = e.subscribeLocked(true)
	}
	wc := t.snapshot()
	ctx, cancel := context.WithCancel(base)
	e.cancelRun = cancel
	return &wc, ctx, cancel, sub, nil
}

// run executes the Handler on wc and commits the result. The caller
// holds e.procMu.
func (s *Server) run(ctx context.Context, cancel context.CancelFunc, e *taskEntry, wc *Task) {
	defer cancel()
	sentState, sentMsg, sentTS := wc.Status.State, wc.Status.Message, wc.Status.Timestamp
	sentArtifacts := map[string]bool{}
	for _, a := range wc.Artifacts {
		sentArtifacts[a.ArtifactID] = true
	}
	wc.emit = func(ev StreamResponse) {
		if ev.StatusUpdate != nil {
			sentState, sentMsg, sentTS = wc.Status.State, wc.Status.Message, wc.Status.Timestamp
		}
		if ev.ArtifactUpdate != nil {
			sentArtifacts[ev.ArtifactUpdate.Artifact.ArtifactID] = true
		}
		snap := wc.snapshot()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.canceled {
			return
		}
		e.task, e.updated = &snap, time.Now().UTC()
		e.broadcastLocked(ev)
	}

	err := s.callHandler(ctx, wc)
	wc.emit = nil
	now := time.Now().UTC()
	switch {
	case err != nil:
		msg := AgentText(err.Error())
		msg.TaskID, msg.ContextID = wc.ID, wc.ContextID
		wc.Status = TaskStatus{State: TaskStateFailed, Message: &msg, Timestamp: now}
	case !wc.Status.State.Terminal() && !wc.Status.State.Interrupted():
		wc.Status.State = TaskStateCompleted
	}
	if (wc.Status.State != sentState || wc.Status.Message != sentMsg) && wc.Status.Timestamp.Equal(sentTS) {
		wc.Status.Timestamp = now
	}
	var events []StreamResponse
	for i := range wc.Artifacts {
		a := &wc.Artifacts[i]
		if a.ArtifactID == "" {
			a.ArtifactID = uuid.NewString()
		}
		if !sentArtifacts[a.ArtifactID] {
			events = append(events, StreamResponse{ArtifactUpdate: &TaskArtifactUpdateEvent{
				TaskID: wc.ID, ContextID: wc.ContextID, Artifact: *a, LastChunk: true,
			}})
		}
	}
	if !wc.Status.Timestamp.Equal(sentTS) || wc.Status.State != sentState {
		events = append(events, StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{
			TaskID: wc.ID, ContextID: wc.ContextID, Status: wc.Status,
		}})
	}
	snap := wc.snapshot()

	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancelRun = nil
	if e.canceled {
		return
	}
	e.task, e.updated = &snap, now
	for _, ev := range events {
		e.broadcastLocked(ev)
	}
	e.closeSubsLocked(!snap.Status.State.Terminal())
}

// callHandler runs the Handler, turning a panic into an error.
func (s *Server) callHandler(ctx context.Context, t *Task) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("a2a: handler panic: %v", r)
		}
	}()
	return s.handler.Handle(ctx, t)
}

// send runs one message to the end of its turn, or, with
// returnImmediately, until it starts, and returns the task.
func (s *Server) send(ctx context.Context, a *sendArgs) (Task, *failure) {
	e, created, f := s.begin(a)
	if f != nil {
		return Task{}, f
	}
	e.procMu.Lock()
	immediate := a.cfg != nil && a.cfg.ReturnImmediately
	base := ctx
	if immediate {
		base = context.WithoutCancel(ctx)
	}
	wc, runCtx, cancel, _, f := s.start(e, a, created, base, false)
	if f != nil {
		e.procMu.Unlock()
		return Task{}, f
	}
	if immediate {
		snap := e.snapshot()
		go func() {
			defer s.wg.Done()
			defer e.procMu.Unlock()
			s.run(runCtx, cancel, e, wc)
		}()
		return snap, nil
	}
	defer s.wg.Done()
	defer e.procMu.Unlock()
	s.run(runCtx, cancel, e, wc)
	return e.snapshot(), nil
}

func (s *Server) handleSendMessage(ctx context.Context, req rpcMessage) rpcMessage {
	var p SendMessageRequest
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return invalid("params", err.Error()).reply(req.ID)
	}
	t, f := s.send(ctx, &sendArgs{msg: p.Message, metadata: p.Metadata, cfg: p.Configuration})
	if f != nil {
		return f.reply(req.ID)
	}
	if p.Configuration != nil {
		trimHistory(&t, p.Configuration.HistoryLength)
	}
	return successReply(req.ID, SendMessageResponse{Task: &t})
}

func (s *Server) handleSendStreamingMessage(w http.ResponseWriter, r *http.Request, req rpcMessage) {
	if !s.card.Capabilities.Streaming {
		writeJSONRPC(w, fail(ErrCodeUnsupportedOperation, "Streaming is not supported").reply(req.ID))
		return
	}
	var p SendMessageRequest
	if err := json.Unmarshal(req.Params, &p); err != nil {
		writeJSONRPC(w, invalid("params", err.Error()).reply(req.ID))
		return
	}
	a := &sendArgs{msg: p.Message, metadata: p.Metadata, cfg: p.Configuration}
	e, created, f := s.begin(a)
	if f != nil {
		writeJSONRPC(w, f.reply(req.ID))
		return
	}
	e.procMu.Lock()
	// The task outlives the stream: a client that disconnects does not
	// cancel it.
	wc, runCtx, cancel, sub, f := s.start(e, a, created, context.WithoutCancel(r.Context()), true)
	if f != nil {
		e.procMu.Unlock()
		writeJSONRPC(w, f.reply(req.ID))
		return
	}
	go func() {
		defer s.wg.Done()
		defer e.procMu.Unlock()
		s.run(runCtx, cancel, e, wc)
	}()
	s.pump(w, r, req.ID, e, sub)
}

func (s *Server) handleSubscribeToTask(w http.ResponseWriter, r *http.Request, req rpcMessage) {
	if !s.card.Capabilities.Streaming {
		writeJSONRPC(w, fail(ErrCodeUnsupportedOperation, "Streaming is not supported").reply(req.ID))
		return
	}
	var p SubscribeToTaskRequest
	if err := json.Unmarshal(req.Params, &p); err != nil {
		writeJSONRPC(w, invalid("params", err.Error()).reply(req.ID))
		return
	}
	if p.ID == "" {
		writeJSONRPC(w, invalid("id", "A task id is required").reply(req.ID))
		return
	}
	e, f := s.lookup(p.ID)
	if f != nil {
		writeJSONRPC(w, f.reply(req.ID))
		return
	}
	e.mu.Lock()
	if st := e.task.Status.State; st.Terminal() {
		e.mu.Unlock()
		f := fail(ErrCodeUnsupportedOperation, "Task is in a terminal state")
		f.md = map[string]string{"taskId": p.ID, "state": string(st)}
		writeJSONRPC(w, f.reply(req.ID))
		return
	}
	sub := e.subscribeLocked(false)
	e.mu.Unlock()
	s.pump(w, r, req.ID, e, sub)
}

// pump writes a subscriber's events as Server-Sent Events until the
// stream ends or the client goes away.
func (s *Server) pump(w http.ResponseWriter, r *http.Request, id json.RawMessage, e *taskEntry, sub *subscriber) {
	if id == nil {
		id = json.RawMessage("null")
	}
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	for {
		select {
		case b, ok := <-sub.ch:
			if !ok {
				return
			}
			frame, _ := json.Marshal(rpcMessage{JSONRPC: "2.0", ID: id, Result: b})
			if _, err := fmt.Fprintf(w, "data: %s\n\n", frame); err != nil {
				e.unsubscribe(sub)
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		case <-r.Context().Done():
			e.unsubscribe(sub)
			return
		}
	}
}

func (s *Server) lookup(id string) (*taskEntry, *failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fail(ErrCodeInternalError, "Server is closed")
	}
	e, ok := s.tasks[id]
	if !ok {
		return nil, notFound(id)
	}
	return e, nil
}

func (s *Server) handleGetTask(req rpcMessage) rpcMessage {
	var p GetTaskRequest
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return invalid("params", err.Error()).reply(req.ID)
	}
	if p.ID == "" {
		return invalid("id", "A task id is required").reply(req.ID)
	}
	if p.HistoryLength != nil && *p.HistoryLength < 0 {
		return invalid("historyLength", "Must not be negative").reply(req.ID)
	}
	e, f := s.lookup(p.ID)
	if f != nil {
		return f.reply(req.ID)
	}
	t := e.snapshot()
	trimHistory(&t, p.HistoryLength)
	return successReply(req.ID, t)
}

func (s *Server) handleCancelTask(req rpcMessage) rpcMessage {
	var p CancelTaskRequest
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return invalid("params", err.Error()).reply(req.ID)
	}
	if p.ID == "" {
		return invalid("id", "A task id is required").reply(req.ID)
	}
	e, f := s.lookup(p.ID)
	if f != nil {
		return f.reply(req.ID)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	t := e.task
	if t.Status.State.Terminal() {
		f := fail(ErrCodeTaskNotCancelable, "Task is in a terminal state and cannot be canceled")
		f.md = map[string]string{"taskId": t.ID, "state": string(t.Status.State)}
		return f.reply(req.ID)
	}
	now := time.Now().UTC()
	e.canceled = true
	t.Status = TaskStatus{State: TaskStateCanceled, Timestamp: now}
	e.updated = now
	if e.cancelRun != nil {
		e.cancelRun()
	}
	e.broadcastLocked(StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: t.ID, ContextID: t.ContextID, Status: t.Status}})
	e.closeSubsLocked(false)
	return successReply(req.ID, t.snapshot())
}

func (s *Server) handleListTasks(req rpcMessage) rpcMessage {
	var p ListTasksRequest
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return invalid("params", err.Error()).reply(req.ID)
		}
	}
	size := defaultPageSize
	if p.PageSize != nil {
		if *p.PageSize < 1 || *p.PageSize > maxPageSize {
			return invalid("pageSize", "Must be between 1 and 100").reply(req.ID)
		}
		size = *p.PageSize
	}
	if p.Status != "" && !knownState(p.Status) {
		return invalid("status", "Unknown task state").reply(req.ID)
	}
	if p.HistoryLength != nil && *p.HistoryLength < 0 {
		return invalid("historyLength", "Must not be negative").reply(req.ID)
	}
	var after *pageCursor
	if p.PageToken != "" {
		c, ok := decodeCursor(p.PageToken)
		if !ok {
			return invalid("pageToken", "Invalid page token").reply(req.ID)
		}
		after = &c
	}

	s.mu.Lock()
	entries := make([]*taskEntry, 0, len(s.tasks))
	for _, e := range s.tasks {
		entries = append(entries, e)
	}
	s.mu.Unlock()
	matched := make([]Task, 0, len(entries))
	for _, e := range entries {
		t := e.snapshot()
		if p.ContextID != "" && t.ContextID != p.ContextID {
			continue
		}
		if p.Status != "" && t.Status.State != p.Status {
			continue
		}
		// Compare the timestamp the client was shown, not the server's
		// finer clock reading: a client passing back a task's published
		// timestamp must not get that task again.
		if p.StatusTimestampAfter != nil && !wireTimestamp(t.Status.Timestamp).After(*p.StatusTimestampAfter) {
			continue
		}
		matched = append(matched, t)
	}
	sort.Slice(matched, func(i, j int) bool { return before(matched[i], matched[j]) })

	from := 0
	if after != nil {
		from = sort.Search(len(matched), func(i int) bool {
			t := matched[i]
			return t.Status.Timestamp.Before(after.ts) || (t.Status.Timestamp.Equal(after.ts) && t.ID > after.id)
		})
	}
	to := min(from+size, len(matched))
	page := matched[from:to]
	next := ""
	if to < len(matched) && to > from {
		last := page[len(page)-1]
		next = encodeCursor(pageCursor{ts: last.Status.Timestamp, id: last.ID})
	}
	for i := range page {
		if !p.IncludeArtifacts {
			page[i].Artifacts = nil
		}
		trimHistory(&page[i], p.HistoryLength)
	}
	return successReply(req.ID, ListTasksResponse{
		Tasks: page, NextPageToken: next, PageSize: size, TotalSize: len(matched),
	})
}

func (s *Server) handleGetExtendedAgentCard(req rpcMessage) rpcMessage {
	if !s.card.Capabilities.ExtendedAgentCard {
		return fail(ErrCodeUnsupportedOperation, "The agent has no extended agent card").reply(req.ID)
	}
	if s.ExtendedCard == nil {
		return fail(ErrCodeExtendedAgentCardNotConfigured, "The extended agent card is not configured").reply(req.ID)
	}
	return successReply(req.ID, normalizeCard(*s.ExtendedCard))
}

func (s *Server) legacySend(ctx context.Context, req rpcMessage) rpcMessage {
	var p legacySendParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errReply(req.ID, &Error{Code: ErrCodeInvalidParams, Message: "decode params: " + err.Error()})
	}
	m, err := fromLegacyMessage(p.Message)
	if err != nil {
		return errReply(req.ID, &Error{Code: ErrCodeInvalidParams, Message: "message: " + err.Error()})
	}
	m.MessageID, m.ContextID = uuid.NewString(), p.SessionID
	t, f := s.send(ctx, &sendArgs{msg: m, metadata: p.Metadata, legacy: true, legacyID: p.ID})
	if f != nil {
		return f.legacyReply(req.ID)
	}
	return successReply(req.ID, toLegacyTask(t))
}

func (s *Server) legacyGet(req rpcMessage) rpcMessage {
	var p legacyGetParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errReply(req.ID, &Error{Code: ErrCodeInvalidParams, Message: "decode params: " + err.Error()})
	}
	if p.ID == "" {
		return errReply(req.ID, &Error{Code: ErrCodeInvalidParams, Message: "id is required"})
	}
	e, f := s.lookup(p.ID)
	if f != nil {
		return f.legacyReply(req.ID)
	}
	t := e.snapshot()
	if p.HistoryLength > 0 {
		trimHistory(&t, &p.HistoryLength)
	}
	return successReply(req.ID, toLegacyTask(t))
}

// evictOneLocked removes the finished task updated longest ago. It
// returns false when every task is still active. The caller holds s.mu.
func (s *Server) evictOneLocked() bool {
	var oldestID string
	var oldest time.Time
	for id, e := range s.tasks {
		e.mu.Lock()
		terminal := e.task.Status.State.Terminal()
		upd := e.updated
		e.mu.Unlock()
		if !terminal {
			continue
		}
		if oldestID == "" || upd.Before(oldest) {
			oldestID, oldest = id, upd
		}
	}
	if oldestID == "" {
		return false
	}
	delete(s.tasks, oldestID)
	return true
}

func (e *taskEntry) snapshot() Task {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.task.snapshot()
}

// subscribeLocked opens a stream whose first event is the task as it is
// now. The caller holds e.mu.
func (e *taskEntry) subscribeLocked(untilIdle bool) *subscriber {
	sub := &subscriber{ch: make(chan []byte, subscriberBuffer), untilIdle: untilIdle}
	snap := e.task.snapshot()
	b, _ := json.Marshal(StreamResponse{Task: &snap})
	sub.ch <- b
	e.subs[sub] = struct{}{}
	return sub
}

func (e *taskEntry) unsubscribe(sub *subscriber) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.subs[sub]; ok {
		delete(e.subs, sub)
		close(sub.ch)
	}
}

// broadcastLocked sends an event to every stream of the task. A stream
// that has fallen too far behind is ended. The caller holds e.mu.
func (e *taskEntry) broadcastLocked(ev StreamResponse) {
	if len(e.subs) == 0 {
		return
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	for sub := range e.subs {
		select {
		case sub.ch <- b:
		default:
			delete(e.subs, sub)
			close(sub.ch)
		}
	}
}

// closeSubsLocked ends the task's streams: only those that last one turn
// when onlyUntilIdle is set, otherwise all. The caller holds e.mu.
func (e *taskEntry) closeSubsLocked(onlyUntilIdle bool) {
	for sub := range e.subs {
		if onlyUntilIdle && !sub.untilIdle {
			continue
		}
		delete(e.subs, sub)
		close(sub.ch)
	}
}

// trimHistory applies a historyLength: nil keeps all, 0 none, n the last n.
func trimHistory(t *Task, n *int) {
	switch {
	case n == nil:
	case *n <= 0:
		t.History = nil
	case len(t.History) > *n:
		t.History = t.History[len(t.History)-*n:]
	}
}

// before orders tasks by status time, newest first, then by id.
func before(a, b Task) bool {
	if !a.Status.Timestamp.Equal(b.Status.Timestamp) {
		return a.Status.Timestamp.After(b.Status.Timestamp)
	}
	return a.ID < b.ID
}

type pageCursor struct {
	ts time.Time
	id string
}

func encodeCursor(c pageCursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(c.ts.UnixNano(), 10) + ":" + c.id))
}

func decodeCursor(s string) (pageCursor, bool) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return pageCursor{}, false
	}
	ns, id, ok := strings.Cut(string(b), ":")
	if !ok {
		return pageCursor{}, false
	}
	n, err := strconv.ParseInt(ns, 10, 64)
	if err != nil {
		return pageCursor{}, false
	}
	return pageCursor{ts: time.Unix(0, n).UTC(), id: id}, true
}

func knownState(s TaskState) bool {
	switch s {
	case TaskStateSubmitted, TaskStateWorking, TaskStateCompleted, TaskStateFailed,
		TaskStateCanceled, TaskStateInputRequired, TaskStateRejected, TaskStateAuthRequired:
		return true
	}
	return false
}

func copyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func successReply(id json.RawMessage, result any) rpcMessage {
	raw, err := json.Marshal(result)
	if err != nil {
		return errReply(id, &Error{Code: ErrCodeInternalError, Message: "Internal error"})
	}
	return rpcMessage{JSONRPC: "2.0", ID: id, Result: raw}
}

func errReply(id json.RawMessage, e *Error) rpcMessage {
	if id == nil {
		id = json.RawMessage("null")
	}
	return rpcMessage{JSONRPC: "2.0", ID: id, Error: e}
}

// writeJSONRPC writes a JSON-RPC reply. The binding answers HTTP 200
// even for errors: the error lives in the envelope.
func writeJSONRPC(w http.ResponseWriter, msg rpcMessage) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(msg)
}

var (
	_ http.Handler = (*Server)(nil)
	_ Handler      = HandlerFunc(nil)
)
