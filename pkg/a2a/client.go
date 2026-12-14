package a2a

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

// maxResponseBytes caps how much of a remote agent's response, or of one
// streamed event, the client buffers. A hostile agent could otherwise
// stream an arbitrarily large body and exhaust memory.
const maxResponseBytes = 4 << 20

// Client speaks A2A 1.0's JSON-RPC binding to one remote agent. The zero
// value is not usable; call NewClient or NewClientFromCard.
type Client struct {
	baseURL    string
	http       *http.Client
	id         atomic.Int64
	tenant     string
	extensions string // the A2A-Extensions header value
	tracer     trace.Tracer

	// AgentCardURL overrides the discovery URL (baseURL + AgentCardPath).
	// Set it when the card is served from another host than the
	// JSON-RPC endpoint.
	AgentCardURL string
}

// NewClient returns a Client for the agent whose JSON-RPC endpoint is
// baseURL. The default http.Client times out after 60 seconds and
// refuses redirects to another host.
func NewClient(baseURL string, opts ...ClientOption) *Client {
	c := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http: &http.Client{
			Timeout: 60 * time.Second,
			// Go's default follows redirects to any host, which turns a
			// semi-trusted agent URL into an SSRF pivot (a 302 to
			// 169.254.169.254 or localhost).
			CheckRedirect: rejectCrossHostRedirect,
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// NewClientFromCard returns a Client for the card's first JSON-RPC
// interface that speaks ProtocolVersion, sending that interface's tenant
// in every request.
func NewClientFromCard(card AgentCard, opts ...ClientOption) (*Client, error) {
	i, ok := card.Interface(BindingJSONRPC)
	if !ok {
		return nil, fmt.Errorf("a2a: agent %q declares no JSON-RPC interface for A2A %s", card.Name, ProtocolVersion)
	}
	c := NewClient(i.URL, opts...)
	if c.tenant == "" {
		c.tenant = i.Tenant
	}
	return c, nil
}

// rejectCrossHostRedirect permits redirects that stay on the same host
// and rejects any other.
func rejectCrossHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if req.URL.Host != via[len(via)-1].URL.Host {
		return fmt.Errorf("a2a: refusing cross-host redirect to %q", req.URL.Host)
	}
	return nil
}

// ClientOption configures NewClient.
type ClientOption func(*Client)

// WithHTTPClient replaces the default http.Client. Streams last as long
// as the task runs, so a client used for streaming should have no
// Timeout; bound each call with its context instead.
func WithHTTPClient(client *http.Client) ClientOption {
	return func(c *Client) {
		if client != nil {
			c.http = client
		}
	}
}

// WithTenant sets the tenant sent in every request.
func WithTenant(tenant string) ClientOption {
	return func(c *Client) { c.tenant = tenant }
}

// WithExtensions declares, in the A2A-Extensions header of every request,
// the extension URIs the client supports.
func WithExtensions(uris ...string) ClientOption {
	return func(c *Client) {
		all := append(strings.Split(c.extensions, ","), uris...)
		kept := all[:0]
		for _, u := range all {
			if u = strings.TrimSpace(u); u != "" {
				kept = append(kept, u)
			}
		}
		c.extensions = strings.Join(kept, ",")
	}
}

// FetchAgentCard fetches the agent's card from AgentCardURL, or from
// baseURL + AgentCardPath.
func (c *Client) FetchAgentCard(ctx context.Context) (AgentCard, error) {
	url := c.AgentCardURL
	if url == "" {
		url = c.baseURL + AgentCardPath
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return AgentCard{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return AgentCard{}, fmt.Errorf("a2a: fetch agent card: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readCapped(resp.Body)
	if err != nil {
		return AgentCard{}, fmt.Errorf("a2a: agent card: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return AgentCard{}, fmt.Errorf("a2a: agent card HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var card AgentCard
	if err := json.Unmarshal(raw, &card); err != nil {
		return AgentCard{}, fmt.Errorf("a2a: decode agent card: %w", err)
	}
	return card, nil
}

// SendMessage sends a message and returns the agent's answer: a task, or
// a direct message. A message without an id gets one, and one without a
// role is sent as the user's.
func (c *Client) SendMessage(ctx context.Context, req SendMessageRequest) (*SendMessageResponse, error) {
	if err := c.prepare(&req); err != nil {
		return nil, err
	}
	var out SendMessageResponse
	if err := c.call(ctx, MethodSendMessage, req, &out); err != nil {
		return nil, err
	}
	if (out.Task == nil) == (out.Message == nil) {
		return nil, errors.New("a2a: SendMessage: the response must hold exactly one of task or message")
	}
	if out.Task != nil {
		out.Task.SessionID = out.Task.ContextID
	}
	return &out, nil
}

// SendStreamingMessage sends a message and yields the agent's events as
// they happen: first a task or a message, then the task's status and
// artifact updates. The sequence ends when the agent closes the stream;
// an error ends it early. Breaking out of the loop closes the stream
// without canceling the task.
func (c *Client) SendStreamingMessage(ctx context.Context, req SendMessageRequest) iter.Seq2[StreamResponse, error] {
	if err := c.prepare(&req); err != nil {
		return func(yield func(StreamResponse, error) bool) { yield(StreamResponse{}, err) }
	}
	return c.stream(ctx, MethodSendStreamingMessage, req)
}

// SubscribeToTask streams the events of a task that has not finished:
// first the task as it is now, then its updates.
func (c *Client) SubscribeToTask(ctx context.Context, id string) iter.Seq2[StreamResponse, error] {
	if id == "" {
		return func(yield func(StreamResponse, error) bool) {
			yield(StreamResponse{}, errors.New("a2a: SubscribeToTask: id is required"))
		}
	}
	return c.stream(ctx, MethodSubscribeToTask, SubscribeToTaskRequest{Tenant: c.tenant, ID: id})
}

func (c *Client) prepare(req *SendMessageRequest) error {
	if len(req.Message.Parts) == 0 {
		return errors.New("a2a: message has no parts")
	}
	if req.Message.MessageID == "" {
		req.Message.MessageID = uuid.NewString()
	}
	if req.Message.Role == "" {
		req.Message.Role = RoleUser
	}
	if req.Tenant == "" {
		req.Tenant = c.tenant
	}
	return nil
}

// SendTask sends a message and returns the resulting task. Without
// WithTaskID the agent starts a new task; pass the returned Task.ID to
// continue it, for instance to answer an input-required state.
func (c *Client) SendTask(ctx context.Context, message Message, opts ...SendOption) (*Task, error) {
	req := SendMessageRequest{Message: message}
	for _, opt := range opts {
		opt(&req)
	}
	if len(req.Message.Parts) == 0 {
		return nil, errors.New("a2a: SendTask: message has no parts")
	}
	resp, err := c.SendMessage(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.Task == nil {
		return nil, errors.New("a2a: SendTask: the agent answered with a message, not a task; use SendMessage")
	}
	return resp.Task, nil
}

// SendOption configures SendTask.
type SendOption func(*SendMessageRequest)

// WithTaskID continues an existing task, for instance one waiting for
// input. The agent answers an unknown id with ErrCodeTaskNotFound.
func WithTaskID(id string) SendOption {
	return func(r *SendMessageRequest) { r.Message.TaskID = id }
}

// WithContextID places the message in an existing conversation context.
func WithContextID(id string) SendOption {
	return func(r *SendMessageRequest) { r.Message.ContextID = id }
}

// WithSessionID places the message in an existing conversation context.
//
// Deprecated: use WithContextID.
func WithSessionID(id string) SendOption { return WithContextID(id) }

// WithMetadata attaches metadata to the request.
func WithMetadata(md map[string]any) SendOption {
	return func(r *SendMessageRequest) { r.Metadata = md }
}

// WithReturnImmediately returns the task as soon as the agent creates it,
// instead of when it finishes or needs input.
func WithReturnImmediately() SendOption {
	return func(r *SendMessageRequest) {
		if r.Configuration == nil {
			r.Configuration = &SendMessageConfiguration{}
		}
		r.Configuration.ReturnImmediately = true
	}
}

// GetTask fetches a task. historyLength > 0 returns at most that many
// recent messages, 0 the agent's default (usually all), and a negative
// value none.
func (c *Client) GetTask(ctx context.Context, id string, historyLength int) (*Task, error) {
	if id == "" {
		return nil, errors.New("a2a: GetTask: id is required")
	}
	req := GetTaskRequest{Tenant: c.tenant, ID: id}
	switch {
	case historyLength > 0:
		req.HistoryLength = &historyLength
	case historyLength < 0:
		zero := 0
		req.HistoryLength = &zero
	}
	var out Task
	if err := c.call(ctx, MethodGetTask, req, &out); err != nil {
		return nil, err
	}
	out.SessionID = out.ContextID
	return &out, nil
}

// ListTasks lists the tasks visible to the client, most recently updated
// first. Pass the response's NextPageToken as PageToken for the next
// page; it is empty on the last.
func (c *Client) ListTasks(ctx context.Context, req ListTasksRequest) (*ListTasksResponse, error) {
	if req.Tenant == "" {
		req.Tenant = c.tenant
	}
	if req.StatusTimestampAfter != nil {
		t := req.StatusTimestampAfter.UTC()
		req.StatusTimestampAfter = &t
	}
	var out ListTasksResponse
	if err := c.call(ctx, MethodListTasks, req, &out); err != nil {
		return nil, err
	}
	for i := range out.Tasks {
		out.Tasks[i].SessionID = out.Tasks[i].ContextID
	}
	return &out, nil
}

// CancelTask asks the agent to cancel a task and returns its state.
func (c *Client) CancelTask(ctx context.Context, id string) (*Task, error) {
	if id == "" {
		return nil, errors.New("a2a: CancelTask: id is required")
	}
	var out Task
	if err := c.call(ctx, MethodCancelTask, CancelTaskRequest{Tenant: c.tenant, ID: id}, &out); err != nil {
		return nil, err
	}
	out.SessionID = out.ContextID
	return &out, nil
}

// GetExtendedAgentCard fetches the card the agent shows authenticated
// clients. Authenticate through the http.Client given to WithHTTPClient.
func (c *Client) GetExtendedAgentCard(ctx context.Context) (AgentCard, error) {
	var out AgentCard
	params := map[string]string{}
	if c.tenant != "" {
		params["tenant"] = c.tenant
	}
	err := c.call(ctx, MethodGetExtendedAgentCard, params, &out)
	return out, err
}

// CreateTaskPushNotificationConfig registers a webhook for a task's
// updates, on agents that send push notifications.
func (c *Client) CreateTaskPushNotificationConfig(ctx context.Context, cfg TaskPushNotificationConfig) (*TaskPushNotificationConfig, error) {
	if cfg.Tenant == "" {
		cfg.Tenant = c.tenant
	}
	var out TaskPushNotificationConfig
	if err := c.call(ctx, MethodCreatePushConfig, cfg, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTaskPushNotificationConfig fetches one webhook of a task.
func (c *Client) GetTaskPushNotificationConfig(ctx context.Context, taskID, id string) (*TaskPushNotificationConfig, error) {
	var out TaskPushNotificationConfig
	req := GetTaskPushNotificationConfigRequest{Tenant: c.tenant, TaskID: taskID, ID: id}
	if err := c.call(ctx, MethodGetPushConfig, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListTaskPushNotificationConfigs lists the webhooks of a task.
func (c *Client) ListTaskPushNotificationConfigs(ctx context.Context, req ListTaskPushNotificationConfigsRequest) (*ListTaskPushNotificationConfigsResponse, error) {
	if req.Tenant == "" {
		req.Tenant = c.tenant
	}
	var out ListTaskPushNotificationConfigsResponse
	if err := c.call(ctx, MethodListPushConfigs, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteTaskPushNotificationConfig removes a webhook of a task.
func (c *Client) DeleteTaskPushNotificationConfig(ctx context.Context, taskID, id string) error {
	req := GetTaskPushNotificationConfigRequest{Tenant: c.tenant, TaskID: taskID, ID: id}
	return c.call(ctx, MethodDeletePushConfig, req, nil)
}

// newRequest builds the HTTP request of one JSON-RPC call.
func (c *Client) newRequest(ctx context.Context, method string, params any, accept string) (*http.Request, error) {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("a2a: encode %s params: %w", method, err)
	}
	id, _ := json.Marshal(c.id.Add(1))
	body, err := json.Marshal(rpcMessage{JSONRPC: "2.0", ID: id, Method: method, Params: rawParams})
	if err != nil {
		return nil, fmt.Errorf("a2a: encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	req.Header.Set(HeaderVersion, ProtocolVersion)
	if c.extensions != "" {
		req.Header.Set(HeaderExtensions, c.extensions)
	}
	c.injectTrace(ctx, req.Header)
	return req, nil
}

// call issues a JSON-RPC request and decodes its result into out.
func (c *Client) call(ctx context.Context, method string, params, out any) (err error) {
	ctx, span := c.startClientSpan(ctx, method, c.baseURL)
	defer func() { endSpan(span, err) }()
	req, err := c.newRequest(ctx, method, params, "application/json")
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("a2a: HTTP transport: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := readCapped(resp.Body)
	if err != nil {
		return fmt.Errorf("a2a: response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("a2a: HTTP %d: %s", resp.StatusCode, string(respBody))
	}
	return decodeResult(method, respBody, out)
}

func decodeResult(method string, body []byte, out any) error {
	var msg rpcMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return fmt.Errorf("a2a: decode response: %w", err)
	}
	if msg.Error != nil {
		return msg.Error
	}
	if out == nil || len(msg.Result) == 0 {
		return nil
	}
	if err := json.Unmarshal(msg.Result, out); err != nil {
		return fmt.Errorf("a2a: decode %s result: %w", method, err)
	}
	return nil
}

// stream issues a streaming JSON-RPC request and yields its events.
func (c *Client) stream(ctx context.Context, method string, params any) iter.Seq2[StreamResponse, error] {
	return func(yield func(StreamResponse, error) bool) {
		sctx, span := c.startClientSpan(ctx, method, c.baseURL)
		var streamErr error
		defer func() { endSpan(span, streamErr) }()
		yield = recordStreamError(yield, &streamErr)
		sctx, cancel := context.WithCancel(sctx)
		defer cancel()
		req, err := c.newRequest(sctx, method, params, "text/event-stream")
		if err != nil {
			yield(StreamResponse{}, err)
			return
		}
		resp, err := c.http.Do(req)
		if err != nil {
			yield(StreamResponse{}, fmt.Errorf("a2a: HTTP transport: %w", err))
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			body, _ := readCapped(resp.Body)
			yield(StreamResponse{}, fmt.Errorf("a2a: HTTP %d: %s", resp.StatusCode, string(body)))
			return
		}
		if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			// An error before the stream starts comes back as plain JSON.
			body, err := readCapped(resp.Body)
			if err == nil {
				err = decodeResult(method, body, nil)
			}
			if err == nil {
				err = fmt.Errorf("a2a: %s: expected an event stream, got %q", method, resp.Header.Get("Content-Type"))
			}
			yield(StreamResponse{}, err)
			return
		}
		for data, err := range sseEvents(resp.Body) {
			if err != nil {
				yield(StreamResponse{}, fmt.Errorf("a2a: %s stream: %w", method, err))
				return
			}
			var ev StreamResponse
			if err := decodeResult(method, data, &ev); err != nil {
				yield(StreamResponse{}, err)
				return
			}
			if ev.Task != nil {
				ev.Task.SessionID = ev.Task.ContextID
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// sseEvents yields the data of each Server-Sent Event in r, refusing an
// event larger than maxResponseBytes.
func sseEvents(r io.Reader) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		br := bufio.NewReaderSize(r, 64<<10)
		var data []byte
		for {
			line, err := readLine(br, maxResponseBytes-len(data))
			if err != nil && !errors.Is(err, io.EOF) {
				yield(nil, err)
				return
			}
			if len(line) == 0 && (err == nil || len(data) > 0) {
				if len(data) > 0 && !yield(data, nil) {
					return
				}
				data = nil
			} else if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
				v = bytes.TrimPrefix(v, []byte(" "))
				if len(data) > 0 {
					data = append(data, '\n')
				}
				data = append(data, v...)
			}
			if err != nil {
				if len(data) > 0 {
					yield(data, nil)
				}
				return
			}
		}
	}
}

// readLine reads one line without its terminator, failing when it is
// longer than limit.
func readLine(br *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			return line, err
		}
		line = append(line, chunk...)
		if len(line) > limit {
			return nil, fmt.Errorf("event exceeds %d bytes", maxResponseBytes)
		}
		if !isPrefix {
			return line, nil
		}
	}
}

// readCapped reads a body of at most maxResponseBytes.
func readCapped(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxResponseBytes {
		return nil, fmt.Errorf("exceeds %d bytes", maxResponseBytes)
	}
	return b, nil
}
