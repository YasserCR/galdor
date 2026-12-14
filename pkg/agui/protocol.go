package agui

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ProtocolVersion is the AG-UI protocol version this package speaks.
const ProtocolVersion = "1.0"

// RunAgentInput is the body of a run request.
type RunAgentInput struct {
	ThreadID        string          `json:"threadId"`
	RunID           string          `json:"runId"`
	ProtocolVersion string          `json:"protocolVersion,omitempty"`
	ParentRunID     string          `json:"parentRunId,omitempty"`
	State           json.RawMessage `json:"state,omitempty"`
	Messages        []Message       `json:"messages"`
	Tools           []Tool          `json:"tools,omitempty"`
	Context         []Context       `json:"context,omitempty"`
	ForwardedProps  json.RawMessage `json:"forwardedProps,omitempty"`
	Resume          []ResumeEntry   `json:"resume,omitempty"`
}

// Message is one conversation message. Role selects which fields apply:
// user and tool content may be a string or a list of content parts;
// developer, system and assistant content is a string.
type Message struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  []ToolCall      `json:"toolCalls,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// ContentPart is one part of multimodal content.
type ContentPart struct {
	Type   string         `json:"type"`
	Text   string         `json:"text,omitempty"`
	Source *ContentSource `json:"source,omitempty"`
}

// ContentSource locates the data of an image, audio, video or document
// part.
type ContentSource struct {
	Type     string `json:"type"` // data, url or file
	Value    string `json:"value"`
	MimeType string `json:"mimeType,omitempty"`
}

// ToolCall is a call an assistant message made.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names the tool and carries its arguments as a JSON string.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool is a tool the client offers and runs itself.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// Context is a piece of application context for the agent.
type Context struct {
	Description string `json:"description"`
	Value       string `json:"value"`
}

// ResumeEntry answers an interrupt from the previous run.
type ResumeEntry struct {
	InterruptID string          `json:"interruptId"`
	Status      string          `json:"status"` // resolved or cancelled
	Payload     json.RawMessage `json:"payload,omitempty"`
}

// Interrupt asks the client for input before the run can continue.
type Interrupt struct {
	ID             string          `json:"id"`
	Reason         string          `json:"reason"`
	Message        string          `json:"message,omitempty"`
	ToolCallID     string          `json:"toolCallId,omitempty"`
	ResponseSchema json.RawMessage `json:"responseSchema,omitempty"`
}

// Outcome says how a finished run ended.
type Outcome struct {
	Type               string      `json:"type"` // success, interrupt or cancelled
	PendingToolCallIDs []string    `json:"pendingToolCallIds,omitempty"`
	Interrupts         []Interrupt `json:"interrupts,omitempty"`
}

// TokenUsage reports the tokens a run used.
type TokenUsage struct {
	Provider              string `json:"provider,omitempty"`
	Model                 string `json:"model,omitempty"`
	InputTokens           int    `json:"inputTokens,omitempty"`
	OutputTokens          int    `json:"outputTokens,omitempty"`
	TotalTokens           int    `json:"totalTokens,omitempty"`
	ReasoningTokens       int    `json:"reasoningTokens,omitempty"`
	CachedInputTokens     int    `json:"cachedInputTokens,omitempty"`
	CacheWriteInputTokens int    `json:"cacheWriteInputTokens,omitempty"`
}

// Event types this package emits.
const (
	EventRunStarted         = "RUN_STARTED"
	EventRunFinished        = "RUN_FINISHED"
	EventRunError           = "RUN_ERROR"
	EventTextMessageStart   = "TEXT_MESSAGE_START"
	EventTextMessageContent = "TEXT_MESSAGE_CONTENT"
	EventTextMessageEnd     = "TEXT_MESSAGE_END"
	EventToolCallStart      = "TOOL_CALL_START"
	EventToolCallArgs       = "TOOL_CALL_ARGS"
	EventToolCallEnd        = "TOOL_CALL_END"
	EventToolCallResult     = "TOOL_CALL_RESULT"
	EventReasoningStart     = "REASONING_START"
	EventReasoningEnd       = "REASONING_END"
	EventReasoningMsgStart  = "REASONING_MESSAGE_START"
	EventReasoningMsgDelta  = "REASONING_MESSAGE_CONTENT"
	EventReasoningMsgEnd    = "REASONING_MESSAGE_END"
)

// Event is one protocol event. Type selects which fields are set;
// optional fields are omitted when empty, as the protocol requires.
type Event struct {
	Type            string       `json:"type"`
	Timestamp       int64        `json:"timestamp,omitempty"`
	ThreadID        string       `json:"threadId,omitempty"`
	RunID           string       `json:"runId,omitempty"`
	ParentRunID     string       `json:"parentRunId,omitempty"`
	ProtocolVersion string       `json:"protocolVersion,omitempty"`
	MessageID       string       `json:"messageId,omitempty"`
	Role            string       `json:"role,omitempty"`
	Delta           *string      `json:"delta,omitempty"`
	ToolCallID      string       `json:"toolCallId,omitempty"`
	ToolCallName    string       `json:"toolCallName,omitempty"`
	ParentMessageID string       `json:"parentMessageId,omitempty"`
	Content         *string      `json:"content,omitempty"`
	Outcome         *Outcome     `json:"outcome,omitempty"`
	Usage           []TokenUsage `json:"usage,omitempty"`
	Message         string       `json:"message,omitempty"`
	Code            string       `json:"code,omitempty"`
}

// textContent reads a string-or-parts content field as text and image
// parts. Parts of other kinds are an error.
func decodeContent(raw json.RawMessage) (text string, parts []ContentPart, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	if raw[0] == '"' {
		err = json.Unmarshal(raw, &text)
		return text, nil, err
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", nil, errors.New("content must be a string or a list of content parts")
	}
	for _, p := range parts {
		switch p.Type {
		case "text":
		case "image":
			if p.Source == nil || p.Source.Value == "" {
				return "", nil, errors.New("image part without a source")
			}
			if p.Source.Type != "data" && p.Source.Type != "url" {
				return "", nil, fmt.Errorf("image source type %q is not supported", p.Source.Type)
			}
		default:
			return "", nil, fmt.Errorf("content part type %q is not supported", p.Type)
		}
	}
	return "", parts, nil
}
