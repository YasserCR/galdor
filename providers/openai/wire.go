package openai

import (
	"bytes"
	"encoding/json"
)

// Wire types mirror the OpenAI Chat Completions API at /v1/chat/completions.
// They are kept intentionally separate from galdor's shared schema so
// changes to the wire format never leak upward.

type chatRequest struct {
	Model               string          `json:"model"`
	Messages            []wireMessage   `json:"messages"`
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Stop                []string        `json:"stop,omitempty"`
	Stream              bool            `json:"stream,omitempty"`
	StreamOptions       *wireStreamOpts `json:"stream_options,omitempty"`
	Tools               []wireTool      `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	ResponseFormat      *wireRespFormat `json:"response_format,omitempty"`
	ReasoningEffort     string          `json:"reasoning_effort,omitempty"`
	User                string          `json:"user,omitempty"`
	ParallelToolCall    *bool           `json:"parallel_tool_calls,omitempty"`
}

type wireStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

// wireMessage is one entry in the chat history.
//
// Content can be either a plain string (for simple text messages) or an
// array of content parts (for multimodal). json.RawMessage holds whichever
// form the adapter writes, and the response decoder coerces accordingly.
type wireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	Name       string          `json:"name,omitempty"`
	ToolCalls  []wireToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`

	// ReasoningContent carries the model's reasoning on responses from
	// OpenAI-compatible reasoning models (e.g. DeepSeek-R1). OpenAI's own
	// API hides reasoning, so this is empty there. Request-only on the
	// way out (never sent); surfaced as a thinking part on the way in.
	ReasoningContent string `json:"reasoning_content,omitempty"`
}

// wireContentPart is one entry in the array form of message content.
type wireContentPart struct {
	Type string `json:"type"`

	// type=text
	Text string `json:"text,omitempty"`

	// type=image_url
	ImageURL *wireImageURL `json:"image_url,omitempty"`
}

type wireImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"` // "low", "high", "auto"
}

type wireTool struct {
	Type     string       `json:"type"` // "function"
	Function wireFuncDecl `json:"function"`
}

type wireFuncDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type wireToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"` // "function"
	Function wireFuncCall `json:"function"`

	// Index is only set on streaming deltas.
	Index *int `json:"index,omitempty"`
}

type wireFuncCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"` // JSON-encoded string
}

type wireRespFormat struct {
	Type       string          `json:"type"` // "text", "json_object", "json_schema"
	JSONSchema *wireJSONSchema `json:"json_schema,omitempty"`
}

type wireJSONSchema struct {
	Name   string          `json:"name,omitempty"`
	Strict bool            `json:"strict,omitempty"`
	Schema json.RawMessage `json:"schema"`
}

// chatResponse is the body of a successful non-streaming /v1/chat/completions call.
type chatResponse struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []wireChoice `json:"choices"`
	Usage   wireUsage    `json:"usage"`
}

type wireChoice struct {
	Index        int         `json:"index"`
	Message      wireMessage `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type wireUsage struct {
	PromptTokens            int                   `json:"prompt_tokens"`
	CompletionTokens        int                   `json:"completion_tokens"`
	TotalTokens             int                   `json:"total_tokens"`
	PromptTokensDetails     *wireTokenDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *wireCompletionDetail `json:"completion_tokens_details,omitempty"`
}

type wireTokenDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type wireCompletionDetail struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// chunk is one streaming chat completion chunk.
type chatChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *wireUsage    `json:"usage,omitempty"`
	// Error is set when a provider streams an error frame mid-stream
	// (data: {"error":{...}}). Without this field such a frame parsed to
	// zero choices and was silently ignored, truncating the output.
	Error *chunkError `json:"error,omitempty"`
}

type chunkError struct {
	Type    string     `json:"type"`
	Code    flexString `json:"code"`
	Message string     `json:"message"`
}

type chunkChoice struct {
	Index        int        `json:"index"`
	Delta        chunkDelta `json:"delta"`
	FinishReason string     `json:"finish_reason,omitempty"`
}

type chunkDelta struct {
	Role             string         `json:"role,omitempty"`
	Content          string         `json:"content,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
}

// errorResponse is the body shape OpenAI returns on 4xx/5xx.
type errorResponse struct {
	Error struct {
		Type    string     `json:"type"`
		Code    flexString `json:"code"`
		Param   string     `json:"param,omitempty"`
		Message string     `json:"message"`
		// Metadata is not part of OpenAI's own envelope, but gateways
		// that route to a third-party upstream (OpenRouter) put the
		// upstream's raw response and name here — often the only
		// informative part of the body, next to a generic top-level
		// message like "Provider returned error". Captured as raw JSON
		// so an unexpected shape cannot take the rest of the decode
		// down; see formatErrorMetadata.
		Metadata json.RawMessage `json:"metadata,omitempty"`
	} `json:"error"`
}

// flexString decodes a field the API documents as a string but that some
// OpenAI-compatible gateways send as a number. OpenRouter answers a rate
// limit with {"error":{"code":429,...}}, and because the envelope is
// decoded in one shot the type mismatch took the human-readable message
// down with it: the caller was left with a bare status and no reason.
//
// Anything that is not a JSON string is kept as its literal text, which
// is what the classification below wants to compare against anyway.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(b)
	return nil
}
