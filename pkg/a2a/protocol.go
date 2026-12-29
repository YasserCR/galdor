package a2a

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ProtocolVersion is the A2A protocol version this package speaks. The
// client sends it in the A2A-Version header of every request; the server
// serves requests that declare it and rejects others.
const ProtocolVersion = "1.0"

// AgentCardPath is the well-known location of an agent's card, relative
// to the agent's origin.
const AgentCardPath = "/.well-known/agent-card.json"

// Protocol bindings an AgentInterface may declare.
const (
	BindingJSONRPC  = "JSONRPC"
	BindingGRPC     = "GRPC"
	BindingHTTPJSON = "HTTP+JSON"
)

// Service parameters, sent as HTTP headers.
const (
	HeaderVersion    = "A2A-Version"
	HeaderExtensions = "A2A-Extensions"
)

// JSON-RPC methods.
const (
	MethodSendMessage          = "SendMessage"
	MethodSendStreamingMessage = "SendStreamingMessage"
	MethodGetTask              = "GetTask"
	MethodListTasks            = "ListTasks"
	MethodCancelTask           = "CancelTask"
	MethodSubscribeToTask      = "SubscribeToTask"
	MethodCreatePushConfig     = "CreateTaskPushNotificationConfig"
	MethodGetPushConfig        = "GetTaskPushNotificationConfig"
	MethodListPushConfigs      = "ListTaskPushNotificationConfigs"
	MethodDeletePushConfig     = "DeleteTaskPushNotificationConfig"
	MethodGetExtendedAgentCard = "GetExtendedAgentCard"
)

// Methods of the pre-1.0 protocol, still served by Server for older
// clients.
const (
	// Deprecated: use MethodSendMessage. Server still serves tasks/send
	// in the pre-1.0 wire format.
	MethodTasksSend = "tasks/send"
	// Deprecated: use MethodGetTask. Server still serves tasks/get in the
	// pre-1.0 wire format.
	MethodTasksGet = "tasks/get"
)

// legacyAgentCardPath is where pre-1.0 clients look for the card.
const legacyAgentCardPath = "/.well-known/agent.json"

// AgentCard is the self-description an agent publishes at AgentCardPath:
// who it is, how to reach it, what it can do and how to authenticate.
type AgentCard struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// SupportedInterfaces lists the endpoints that serve the agent, in
	// order of preference.
	SupportedInterfaces  []AgentInterface          `json:"supportedInterfaces"`
	Provider             *AgentProvider            `json:"provider,omitempty"`
	Version              string                    `json:"version"`
	DocumentationURL     string                    `json:"documentationUrl,omitempty"`
	Capabilities         AgentCapabilities         `json:"capabilities"`
	SecuritySchemes      map[string]SecurityScheme `json:"securitySchemes,omitempty"`
	SecurityRequirements []SecurityRequirement     `json:"securityRequirements,omitempty"`
	DefaultInputModes    []string                  `json:"defaultInputModes"`
	DefaultOutputModes   []string                  `json:"defaultOutputModes"`
	Skills               []AgentSkill              `json:"skills"`
	Signatures           []AgentCardSignature      `json:"signatures,omitempty"`
	IconURL              string                    `json:"iconUrl,omitempty"`

	// URL is the agent's JSON-RPC endpoint in the pre-1.0 card. Server
	// publishes it for older clients and, when SupportedInterfaces is
	// empty, derives a JSON-RPC interface from it.
	//
	// Deprecated: declare the endpoint in SupportedInterfaces.
	URL string `json:"url,omitempty"`
}

// Interface returns the first interface with the given binding that
// speaks ProtocolVersion.
func (c AgentCard) Interface(binding string) (AgentInterface, bool) {
	for _, i := range c.SupportedInterfaces {
		if i.ProtocolBinding == binding && sameVersion(i.ProtocolVersion, ProtocolVersion) {
			return i, true
		}
	}
	return AgentInterface{}, false
}

// AgentInterface is one endpoint that serves the agent.
type AgentInterface struct {
	URL             string `json:"url"`
	ProtocolBinding string `json:"protocolBinding"` // BindingJSONRPC, BindingGRPC, BindingHTTPJSON, or a URI
	Tenant          string `json:"tenant,omitempty"`
	ProtocolVersion string `json:"protocolVersion"`
}

// AgentProvider identifies the organization running the agent.
type AgentProvider struct {
	URL          string `json:"url"`
	Organization string `json:"organization"`
}

// AgentCapabilities lists the optional features the agent supports.
type AgentCapabilities struct {
	Streaming         bool             `json:"streaming,omitempty"`
	PushNotifications bool             `json:"pushNotifications,omitempty"`
	Extensions        []AgentExtension `json:"extensions,omitempty"`
	ExtendedAgentCard bool             `json:"extendedAgentCard,omitempty"`
}

// AgentExtension declares a protocol extension the agent supports. A
// client must declare a Required extension in A2A-Extensions to use the
// agent.
type AgentExtension struct {
	URI         string         `json:"uri,omitempty"`
	Description string         `json:"description,omitempty"`
	Required    bool           `json:"required,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
}

// AgentSkill is one thing the agent can do.
type AgentSkill struct {
	ID                   string                `json:"id"`
	Name                 string                `json:"name"`
	Description          string                `json:"description"`
	Tags                 []string              `json:"tags"`
	Examples             []string              `json:"examples,omitempty"`
	InputModes           []string              `json:"inputModes,omitempty"`
	OutputModes          []string              `json:"outputModes,omitempty"`
	SecurityRequirements []SecurityRequirement `json:"securityRequirements,omitempty"`
}

// AgentCardSignature is a JWS signature over the card.
type AgentCardSignature struct {
	Protected string         `json:"protected"`
	Signature string         `json:"signature"`
	Header    map[string]any `json:"header,omitempty"`
}

// SecurityRequirement maps security scheme names to the scopes required.
type SecurityRequirement struct {
	Schemes map[string]StringList `json:"schemes"`
}

// StringList is a list of strings.
type StringList struct {
	List []string `json:"list"`
}

// SecurityScheme describes one way to authenticate. Exactly one field
// is set.
type SecurityScheme struct {
	APIKey        *APIKeySecurityScheme        `json:"apiKeySecurityScheme,omitempty"`
	HTTPAuth      *HTTPAuthSecurityScheme      `json:"httpAuthSecurityScheme,omitempty"`
	OAuth2        *OAuth2SecurityScheme        `json:"oauth2SecurityScheme,omitempty"`
	OpenIDConnect *OpenIDConnectSecurityScheme `json:"openIdConnectSecurityScheme,omitempty"`
	MutualTLS     *MutualTLSSecurityScheme     `json:"mtlsSecurityScheme,omitempty"`
}

// APIKeySecurityScheme is an API key sent in a header, query or cookie.
type APIKeySecurityScheme struct {
	Description string `json:"description,omitempty"`
	Location    string `json:"location"` // "header", "query" or "cookie"
	Name        string `json:"name"`
}

// HTTPAuthSecurityScheme is HTTP authentication, such as Bearer.
type HTTPAuthSecurityScheme struct {
	Description  string `json:"description,omitempty"`
	Scheme       string `json:"scheme"`
	BearerFormat string `json:"bearerFormat,omitempty"`
}

// OAuth2SecurityScheme is OAuth 2.0.
type OAuth2SecurityScheme struct {
	Description       string     `json:"description,omitempty"`
	Flows             OAuthFlows `json:"flows"`
	OAuth2MetadataURL string     `json:"oauth2MetadataUrl,omitempty"`
}

// OAuthFlows holds one OAuth 2.0 flow.
type OAuthFlows struct {
	AuthorizationCode *AuthorizationCodeOAuthFlow `json:"authorizationCode,omitempty"`
	ClientCredentials *ClientCredentialsOAuthFlow `json:"clientCredentials,omitempty"`
	DeviceCode        *DeviceCodeOAuthFlow        `json:"deviceCode,omitempty"`
}

// AuthorizationCodeOAuthFlow is the authorization code flow.
type AuthorizationCodeOAuthFlow struct {
	AuthorizationURL string            `json:"authorizationUrl"`
	TokenURL         string            `json:"tokenUrl"`
	RefreshURL       string            `json:"refreshUrl,omitempty"`
	Scopes           map[string]string `json:"scopes"`
	PKCERequired     bool              `json:"pkceRequired,omitempty"`
}

// ClientCredentialsOAuthFlow is the client credentials flow.
type ClientCredentialsOAuthFlow struct {
	TokenURL   string            `json:"tokenUrl"`
	RefreshURL string            `json:"refreshUrl,omitempty"`
	Scopes     map[string]string `json:"scopes"`
}

// DeviceCodeOAuthFlow is the device authorization flow.
type DeviceCodeOAuthFlow struct {
	DeviceAuthorizationURL string            `json:"deviceAuthorizationUrl"`
	TokenURL               string            `json:"tokenUrl"`
	RefreshURL             string            `json:"refreshUrl,omitempty"`
	Scopes                 map[string]string `json:"scopes"`
}

// OpenIDConnectSecurityScheme is OpenID Connect discovery.
type OpenIDConnectSecurityScheme struct {
	Description      string `json:"description,omitempty"`
	OpenIDConnectURL string `json:"openIdConnectUrl"`
}

// MutualTLSSecurityScheme is mutual TLS.
type MutualTLSSecurityScheme struct {
	Description string `json:"description,omitempty"`
}

// TaskState is the lifecycle state of a task.
type TaskState string

// TaskState values.
const (
	TaskStateUnspecified   TaskState = "TASK_STATE_UNSPECIFIED"
	TaskStateSubmitted     TaskState = "TASK_STATE_SUBMITTED"
	TaskStateWorking       TaskState = "TASK_STATE_WORKING"
	TaskStateCompleted     TaskState = "TASK_STATE_COMPLETED"
	TaskStateFailed        TaskState = "TASK_STATE_FAILED"
	TaskStateCanceled      TaskState = "TASK_STATE_CANCELED"
	TaskStateInputRequired TaskState = "TASK_STATE_INPUT_REQUIRED"
	TaskStateRejected      TaskState = "TASK_STATE_REJECTED"
	TaskStateAuthRequired  TaskState = "TASK_STATE_AUTH_REQUIRED"
)

// Pre-1.0 names of the task states.
const (
	// Deprecated: use TaskStateSubmitted.
	TaskSubmitted = TaskStateSubmitted
	// Deprecated: use TaskStateWorking.
	TaskWorking = TaskStateWorking
	// Deprecated: use TaskStateInputRequired.
	TaskInputRequired = TaskStateInputRequired
	// Deprecated: use TaskStateCompleted.
	TaskCompleted = TaskStateCompleted
	// Deprecated: use TaskStateFailed.
	TaskFailed = TaskStateFailed
	// Deprecated: use TaskStateCanceled.
	TaskCanceled = TaskStateCanceled
)

// Terminal reports whether no further messages are accepted in state s:
// completed, failed, canceled or rejected.
func (s TaskState) Terminal() bool {
	switch s {
	case TaskStateCompleted, TaskStateFailed, TaskStateCanceled, TaskStateRejected:
		return true
	}
	return false
}

// Interrupted reports whether the task waits on the client in state s:
// input required or auth required.
func (s TaskState) Interrupted() bool {
	return s == TaskStateInputRequired || s == TaskStateAuthRequired
}

// Role identifies who sent a message.
type Role string

// Role values.
const (
	RoleUnspecified Role = "ROLE_UNSPECIFIED"
	RoleUser        Role = "ROLE_USER"
	RoleAgent       Role = "ROLE_AGENT"
)

// Task is a stateful unit of work the agent performs for a client.
type Task struct {
	ID        string         `json:"id"`
	ContextID string         `json:"contextId,omitempty"`
	Status    TaskStatus     `json:"status"`
	Artifacts []Artifact     `json:"artifacts,omitempty"`
	History   []Message      `json:"history,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`

	// SessionID mirrors ContextID on tasks that Server and Client return.
	//
	// Deprecated: use ContextID.
	SessionID string `json:"-"`

	// emit, while a Handler runs, publishes updates to the task's
	// subscribers.
	emit func(StreamResponse)
}

// TaskStatus is a task's state at a point in time.
type TaskStatus struct {
	State     TaskState `json:"state"`
	Message   *Message  `json:"message,omitempty"`
	Timestamp time.Time `json:"timestamp,omitzero"`
}

// timestampLayout is UTC with millisecond precision.
const timestampLayout = "2006-01-02T15:04:05.000Z"

// wireTimestamp returns t as the wire carries it: UTC, cut to whole
// milliseconds (timestampLayout).
func wireTimestamp(t time.Time) time.Time { return t.UTC().Truncate(time.Millisecond) }

// MarshalJSON writes the timestamp in UTC with millisecond precision.
func (s TaskStatus) MarshalJSON() ([]byte, error) {
	type plain struct {
		State     TaskState `json:"state"`
		Message   *Message  `json:"message,omitempty"`
		Timestamp string    `json:"timestamp,omitempty"`
	}
	p := plain{State: s.State, Message: s.Message}
	if !s.Timestamp.IsZero() {
		p.Timestamp = wireTimestamp(s.Timestamp).Format(timestampLayout)
	}
	return json.Marshal(p)
}

// Message is one communication turn between a client and an agent.
type Message struct {
	MessageID        string         `json:"messageId"`
	ContextID        string         `json:"contextId,omitempty"`
	TaskID           string         `json:"taskId,omitempty"`
	Role             Role           `json:"role"`
	Parts            []Part         `json:"parts"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	Extensions       []string       `json:"extensions,omitempty"`
	ReferenceTaskIDs []string       `json:"referenceTaskIds,omitempty"`
}

// Text returns the text parts of the message joined with newlines.
func (m Message) Text() string { return partsText(m.Parts) }

// Part is one piece of content: text, raw bytes, a URL, or structured
// data. Exactly one of the four is set.
type Part struct {
	Text string
	Raw  []byte
	URL  string
	Data json.RawMessage

	Metadata  map[string]any
	Filename  string
	MediaType string

	// Type is the pre-1.0 part kind: "text", "file" or "data". It is set
	// on parts read from JSON and by TextPart; it is not sent.
	//
	// Deprecated: use Kind.
	Type string
}

// Kind returns which content the part carries: "text", "raw", "url" or
// "data".
func (p Part) Kind() string {
	switch {
	case p.Raw != nil:
		return "raw"
	case p.URL != "":
		return "url"
	case p.Data != nil:
		return "data"
	}
	return "text"
}

type partJSON struct {
	Text      *string         `json:"text,omitempty"`
	Raw       *string         `json:"raw,omitempty"`
	URL       *string         `json:"url,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Metadata  map[string]any  `json:"metadata,omitempty"`
	Filename  string          `json:"filename,omitempty"`
	MediaType string          `json:"mediaType,omitempty"`
}

// MarshalJSON writes the part's one content field.
func (p Part) MarshalJSON() ([]byte, error) {
	j := partJSON{Metadata: p.Metadata, Filename: p.Filename, MediaType: p.MediaType}
	switch p.Kind() {
	case "raw":
		s := base64.StdEncoding.EncodeToString(p.Raw)
		j.Raw = &s
	case "url":
		j.URL = &p.URL
	case "data":
		j.Data = p.Data
	default:
		j.Text = &p.Text
	}
	return json.Marshal(j)
}

// UnmarshalJSON reads a part, which must carry exactly one content field.
func (p *Part) UnmarshalJSON(b []byte) error {
	var j partJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	n := 0
	*p = Part{Metadata: j.Metadata, Filename: j.Filename, MediaType: j.MediaType}
	if j.Text != nil {
		n++
		p.Text = *j.Text
	}
	if j.Raw != nil {
		n++
		raw, err := decodeBase64(*j.Raw)
		if err != nil {
			return fmt.Errorf("a2a: part raw: %w", err)
		}
		if raw == nil {
			raw = []byte{}
		}
		p.Raw = raw
	}
	if j.URL != nil {
		n++
		p.URL = *j.URL
	}
	if len(j.Data) > 0 {
		n++
		p.Data = j.Data
	}
	if n != 1 {
		return errors.New("a2a: a part must have exactly one of text, raw, url or data")
	}
	p.Type = legacyPartType(p.Kind())
	return nil
}

func legacyPartType(kind string) string {
	switch kind {
	case "raw", "url":
		return "file"
	}
	return kind
}

// decodeBase64 accepts standard and URL-safe Base64, padded or not.
func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	if strings.ContainsAny(s, "-_") {
		return base64.RawURLEncoding.DecodeString(s)
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// TextPart returns a text part.
func TextPart(s string) Part { return Part{Text: s, Type: "text"} }

// DataPart returns a structured-data part holding v encoded as JSON.
func DataPart(v any) (Part, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return Part{}, err
	}
	return Part{Data: b, MediaType: "application/json"}, nil
}

// FilePart returns a part holding the raw bytes of a file.
func FilePart(filename, mediaType string, raw []byte) Part {
	if raw == nil {
		raw = []byte{}
	}
	return Part{Raw: raw, Filename: filename, MediaType: mediaType}
}

// URLPart returns a part pointing at content by URL.
func URLPart(url, filename, mediaType string) Part {
	return Part{URL: url, Filename: filename, MediaType: mediaType}
}

// UserText returns a user message holding one text part, with a fresh
// message id.
func UserText(s string) Message {
	return Message{MessageID: uuid.NewString(), Role: RoleUser, Parts: []Part{TextPart(s)}}
}

// AgentText returns an agent message holding one text part, with a fresh
// message id.
func AgentText(s string) Message {
	return Message{MessageID: uuid.NewString(), Role: RoleAgent, Parts: []Part{TextPart(s)}}
}

func partsText(parts []Part) string {
	var texts []string
	for _, p := range parts {
		if p.Kind() == "text" && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// Artifact is an output a task produced.
type Artifact struct {
	ArtifactID  string         `json:"artifactId"`
	Name        string         `json:"name,omitempty"`
	Description string         `json:"description,omitempty"`
	Parts       []Part         `json:"parts"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	Extensions  []string       `json:"extensions,omitempty"`
}

// Text returns the text parts of the artifact joined with newlines.
func (a Artifact) Text() string { return partsText(a.Parts) }

// TaskStatusUpdateEvent reports a change in a task's status.
type TaskStatusUpdateEvent struct {
	TaskID    string         `json:"taskId"`
	ContextID string         `json:"contextId"`
	Status    TaskStatus     `json:"status"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// TaskArtifactUpdateEvent reports a new artifact, or a chunk of one.
type TaskArtifactUpdateEvent struct {
	TaskID    string         `json:"taskId"`
	ContextID string         `json:"contextId"`
	Artifact  Artifact       `json:"artifact"`
	Append    bool           `json:"append,omitempty"`
	LastChunk bool           `json:"lastChunk,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// StreamResponse is one event of a stream. Exactly one field is set.
type StreamResponse struct {
	Task           *Task                    `json:"task,omitempty"`
	Message        *Message                 `json:"message,omitempty"`
	StatusUpdate   *TaskStatusUpdateEvent   `json:"statusUpdate,omitempty"`
	ArtifactUpdate *TaskArtifactUpdateEvent `json:"artifactUpdate,omitempty"`
}

// SendMessageResponse is the result of SendMessage: a task, or a direct
// message for an interaction that needs no task.
type SendMessageResponse struct {
	Task    *Task    `json:"task,omitempty"`
	Message *Message `json:"message,omitempty"`
}

// SendMessageConfiguration tunes how SendMessage runs.
type SendMessageConfiguration struct {
	AcceptedOutputModes        []string                    `json:"acceptedOutputModes,omitempty"`
	TaskPushNotificationConfig *TaskPushNotificationConfig `json:"taskPushNotificationConfig,omitempty"`
	HistoryLength              *int                        `json:"historyLength,omitempty"`
	// ReturnImmediately returns the task as soon as it is created,
	// instead of when it finishes or needs input.
	ReturnImmediately bool `json:"returnImmediately,omitempty"`
}

// SendMessageRequest is the params of SendMessage and
// SendStreamingMessage.
type SendMessageRequest struct {
	Tenant        string                    `json:"tenant,omitempty"`
	Message       Message                   `json:"message"`
	Configuration *SendMessageConfiguration `json:"configuration,omitempty"`
	Metadata      map[string]any            `json:"metadata,omitempty"`
}

// GetTaskRequest is the params of GetTask.
type GetTaskRequest struct {
	Tenant        string `json:"tenant,omitempty"`
	ID            string `json:"id"`
	HistoryLength *int   `json:"historyLength,omitempty"`
}

// ListTasksRequest is the params of ListTasks. Every filter is optional.
type ListTasksRequest struct {
	Tenant               string     `json:"tenant,omitempty"`
	ContextID            string     `json:"contextId,omitempty"`
	Status               TaskState  `json:"status,omitempty"`
	PageSize             *int       `json:"pageSize,omitempty"`
	PageToken            string     `json:"pageToken,omitempty"`
	HistoryLength        *int       `json:"historyLength,omitempty"`
	StatusTimestampAfter *time.Time `json:"statusTimestampAfter,omitempty"`
	IncludeArtifacts     bool       `json:"includeArtifacts,omitempty"`
}

// ListTasksResponse is the result of ListTasks. NextPageToken is empty on
// the last page.
type ListTasksResponse struct {
	Tasks         []Task `json:"tasks"`
	NextPageToken string `json:"nextPageToken"`
	PageSize      int    `json:"pageSize"`
	TotalSize     int    `json:"totalSize"`
}

// CancelTaskRequest is the params of CancelTask.
type CancelTaskRequest struct {
	Tenant   string         `json:"tenant,omitempty"`
	ID       string         `json:"id"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// SubscribeToTaskRequest is the params of SubscribeToTask.
type SubscribeToTaskRequest struct {
	Tenant string `json:"tenant,omitempty"`
	ID     string `json:"id"`
}

// TaskPushNotificationConfig registers a webhook for a task's updates.
type TaskPushNotificationConfig struct {
	Tenant         string              `json:"tenant,omitempty"`
	ID             string              `json:"id,omitempty"`
	TaskID         string              `json:"taskId,omitempty"`
	URL            string              `json:"url"`
	Token          string              `json:"token,omitempty"`
	Authentication *AuthenticationInfo `json:"authentication,omitempty"`
}

// AuthenticationInfo is how the agent authenticates to a webhook.
type AuthenticationInfo struct {
	Scheme      string `json:"scheme"`
	Credentials string `json:"credentials,omitempty"`
}

// GetTaskPushNotificationConfigRequest is the params of
// GetTaskPushNotificationConfig and DeleteTaskPushNotificationConfig.
type GetTaskPushNotificationConfigRequest struct {
	Tenant string `json:"tenant,omitempty"`
	TaskID string `json:"taskId"`
	ID     string `json:"id"`
}

// ListTaskPushNotificationConfigsRequest is the params of
// ListTaskPushNotificationConfigs.
type ListTaskPushNotificationConfigsRequest struct {
	Tenant    string `json:"tenant,omitempty"`
	TaskID    string `json:"taskId"`
	PageSize  int    `json:"pageSize,omitempty"`
	PageToken string `json:"pageToken,omitempty"`
}

// ListTaskPushNotificationConfigsResponse is the result of
// ListTaskPushNotificationConfigs.
type ListTaskPushNotificationConfigsResponse struct {
	Configs       []TaskPushNotificationConfig `json:"configs"`
	NextPageToken string                       `json:"nextPageToken,omitempty"`
}

// JSON-RPC 2.0 standard error codes.
const (
	ErrCodeParseError     = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternalError  = -32603
)

// A2A error codes.
const (
	ErrCodeTaskNotFound                   = -32001
	ErrCodeTaskNotCancelable              = -32002
	ErrCodePushNotificationNotSupported   = -32003
	ErrCodeUnsupportedOperation           = -32004
	ErrCodeContentTypeNotSupported        = -32005
	ErrCodeInvalidAgentResponse           = -32006
	ErrCodeExtendedAgentCardNotConfigured = -32007
	ErrCodeExtensionSupportRequired       = -32008
	ErrCodeVersionNotSupported            = -32009
)

// ErrCodeInvalidTaskState is the pre-1.0 code for a request the task's
// state does not allow. Server returns it only on tasks/send.
//
// Deprecated: A2A 1.0 answers a message to a finished task with
// ErrCodeUnsupportedOperation and a cancel of one with
// ErrCodeTaskNotCancelable.
const ErrCodeInvalidTaskState = -32002

// errorReasons are the ErrorInfo reasons of the A2A error codes.
var errorReasons = map[int]string{
	ErrCodeTaskNotFound:                   "TASK_NOT_FOUND",
	ErrCodeTaskNotCancelable:              "TASK_NOT_CANCELABLE",
	ErrCodePushNotificationNotSupported:   "PUSH_NOTIFICATION_NOT_SUPPORTED",
	ErrCodeUnsupportedOperation:           "UNSUPPORTED_OPERATION",
	ErrCodeContentTypeNotSupported:        "CONTENT_TYPE_NOT_SUPPORTED",
	ErrCodeInvalidAgentResponse:           "INVALID_AGENT_RESPONSE",
	ErrCodeExtendedAgentCardNotConfigured: "EXTENDED_AGENT_CARD_NOT_CONFIGURED",
	ErrCodeExtensionSupportRequired:       "EXTENSION_SUPPORT_REQUIRED",
	ErrCodeVersionNotSupported:            "VERSION_NOT_SUPPORTED",
}

// errorDomain is the ErrorInfo domain of A2A errors.
const errorDomain = "a2a-protocol.org"

// Error is a JSON-RPC error returned by an agent. Client methods return
// it when the agent answers with one; test Code with errors.As.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("a2a: JSON-RPC %d: %s", e.Code, e.Message)
}

// Reason returns the reason of the error's google.rpc.ErrorInfo detail,
// or "".
func (e *Error) Reason() string {
	var details []map[string]any
	if json.Unmarshal(e.Data, &details) != nil {
		return ""
	}
	for _, d := range details {
		if d["@type"] == errorInfoType {
			r, _ := d["reason"].(string)
			return r
		}
	}
	return ""
}

const (
	errorInfoType  = "type.googleapis.com/google.rpc.ErrorInfo"
	badRequestType = "type.googleapis.com/google.rpc.BadRequest"
)

// rpcMessage is the union JSON-RPC envelope.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// sameVersion reports whether two protocol versions match on
// Major.Minor; a patch number is ignored.
func sameVersion(a, b string) bool {
	return majorMinor(a) == majorMinor(b) && majorMinor(a) != ""
}

func majorMinor(v string) string {
	parts := strings.SplitN(strings.TrimSpace(v), ".", 3)
	if len(parts) < 2 {
		return ""
	}
	return parts[0] + "." + parts[1]
}

// snapshot returns a copy of the task safe to hand out after the caller
// releases the task's lock: slices and maps are copied.
func (t *Task) snapshot() Task {
	cp := *t
	cp.emit = nil
	cp.SessionID = cp.ContextID
	if t.History != nil {
		cp.History = append([]Message(nil), t.History...)
	}
	if t.Artifacts != nil {
		cp.Artifacts = make([]Artifact, len(t.Artifacts))
		for i, a := range t.Artifacts {
			a.Parts = append([]Part(nil), a.Parts...)
			cp.Artifacts[i] = a
		}
	}
	if t.Status.Message != nil {
		m := *t.Status.Message
		cp.Status.Message = &m
	}
	if t.Metadata != nil {
		cp.Metadata = make(map[string]any, len(t.Metadata))
		for k, v := range t.Metadata {
			cp.Metadata[k] = v
		}
	}
	return cp
}

// Append adds a message to the task's history.
func (t *Task) Append(m Message) {
	if m.MessageID == "" {
		m.MessageID = uuid.NewString()
	}
	if m.TaskID == "" {
		m.TaskID = t.ID
	}
	if m.ContextID == "" {
		m.ContextID = t.ContextID
	}
	t.History = append(t.History, m)
}

// SetStatus sets the task's state and status message, stamps the time,
// and, while a Handler runs, sends the change to the task's
// subscribers.
func (t *Task) SetStatus(state TaskState, msg *Message) {
	if msg != nil {
		if msg.MessageID == "" {
			msg.MessageID = uuid.NewString()
		}
		if msg.TaskID == "" {
			msg.TaskID = t.ID
		}
		if msg.ContextID == "" {
			msg.ContextID = t.ContextID
		}
	}
	t.Status = TaskStatus{State: state, Message: msg, Timestamp: time.Now().UTC()}
	if t.emit != nil {
		t.emit(StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{
			TaskID: t.ID, ContextID: t.ContextID, Status: t.Status,
		}})
	}
}

// AddArtifact adds an artifact to the task, giving it an id when it has
// none, and, while a Handler runs, sends it to the task's subscribers.
// It returns the artifact's id.
func (t *Task) AddArtifact(a Artifact) string {
	if a.ArtifactID == "" {
		a.ArtifactID = uuid.NewString()
	}
	t.Artifacts = append(t.Artifacts, a)
	if t.emit != nil {
		t.emit(StreamResponse{ArtifactUpdate: &TaskArtifactUpdateEvent{
			TaskID: t.ID, ContextID: t.ContextID, Artifact: a, LastChunk: true,
		}})
	}
	return a.ArtifactID
}

// AppendArtifact adds parts to the artifact with the given id, creating
// it when the task has none with that id, and, while a Handler runs,
// sends the chunk to the task's subscribers. last marks the final chunk.
func (t *Task) AppendArtifact(artifactID string, parts []Part, last bool) {
	found := false
	for i := range t.Artifacts {
		if t.Artifacts[i].ArtifactID == artifactID {
			t.Artifacts[i].Parts = append(t.Artifacts[i].Parts, parts...)
			found = true
			break
		}
	}
	if !found {
		t.Artifacts = append(t.Artifacts, Artifact{ArtifactID: artifactID, Parts: append([]Part(nil), parts...)})
	}
	if t.emit != nil {
		t.emit(StreamResponse{ArtifactUpdate: &TaskArtifactUpdateEvent{
			TaskID: t.ID, ContextID: t.ContextID,
			Artifact: Artifact{ArtifactID: artifactID, Parts: parts},
			Append:   found, LastChunk: last,
		}})
	}
}
