package deepseek

import "encoding/json"

// Wire types mirror DeepSeek's Chat Completions API at
// https://api.deepseek.com/chat/completions. They are kept separate from
// galdor's shared schema so changes to the wire format never leak upward.

type chatRequest struct {
	Model          string          `json:"model"`
	Messages       []wireMessage   `json:"messages"`
	Thinking       *wireThinking   `json:"thinking,omitempty"`
	Effort         string          `json:"reasoning_effort,omitempty"`
	MaxTokens      *int            `json:"max_tokens,omitempty"`
	Temperature    *float64        `json:"temperature,omitempty"`
	TopP           *float64        `json:"top_p,omitempty"`
	Stop           []string        `json:"stop,omitempty"`
	Stream         bool            `json:"stream,omitempty"`
	StreamOptions  *wireStreamOpts `json:"stream_options,omitempty"`
	Tools          []wireTool      `json:"tools,omitempty"`
	ToolChoice     json.RawMessage `json:"tool_choice,omitempty"`
	ResponseFormat *wireRespFormat `json:"response_format,omitempty"`
	UserID         string          `json:"user_id,omitempty"`
}

// wireThinking turns thinking on or off. Omitted, DeepSeek thinks.
type wireThinking struct {
	Type string `json:"type"` // "enabled" or "disabled"
}

type wireStreamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

// wireMessage is one entry in the chat history, sent or received.
// Content is a string, or a list of parts for a user message with
// images.
type wireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  []wireToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`

	// ReasoningContent is the model's thinking. With tools in the
	// request, DeepSeek requires it back on every earlier assistant turn.
	ReasoningContent string `json:"reasoning_content,omitempty"`

	// ServerToolCalls are the steps in which the model ran web tools,
	// which go back unchanged on the next request.
	ServerToolCalls []json.RawMessage `json:"server_tool_calls,omitempty"`

	// Annotations are the sources the reply cites. Response only.
	Annotations json.RawMessage `json:"annotations,omitempty"`
}

type wireContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *wireImageURL `json:"image_url,omitempty"`
}

type wireImageURL struct {
	URL string `json:"url"`
}

// wireTool is a function tool, or a web tool declared by native.
type wireTool struct {
	Type     string        `json:"type"`
	Function *wireFuncDecl `json:"function,omitempty"`

	native json.RawMessage
}

// MarshalJSON sends a web tool's declaration as is.
func (t wireTool) MarshalJSON() ([]byte, error) {
	if len(t.native) > 0 {
		return t.native, nil
	}
	type plain wireTool
	return json.Marshal(plain(t))
}

type wireFuncDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type wireToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function wireFuncCall `json:"function"`

	// Index is set on streaming deltas only.
	Index *int `json:"index,omitempty"`
}

type wireFuncCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type wireRespFormat struct {
	Type string `json:"type"` // "text" or "json_object"
}

type chatResponse struct {
	ID      string       `json:"id"`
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
	PromptTokens            int `json:"prompt_tokens"`
	CompletionTokens        int `json:"completion_tokens"`
	PromptCacheHitTokens    int `json:"prompt_cache_hit_tokens"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
	ServerToolUse *struct {
		ToolSearch int `json:"tool_search"`
	} `json:"server_tool_use,omitempty"`
}

// chatChunk is one streaming chunk. A generation that fails after the
// stream began ends with a chunk carrying Error and no choices.
type chatChunk struct {
	ID      string        `json:"id"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *wireUsage    `json:"usage,omitempty"`
	Error   *wireError    `json:"error,omitempty"`
}

type chunkChoice struct {
	Delta        wireDelta `json:"delta"`
	FinishReason string    `json:"finish_reason,omitempty"`
}

// wireDelta is a chunk's increment. The last chunk's delta carries the
// whole reply's server tool steps and annotations.
type wireDelta struct {
	Content          string            `json:"content,omitempty"`
	ReasoningContent string            `json:"reasoning_content,omitempty"`
	ToolCalls        []wireToolCall    `json:"tool_calls,omitempty"`
	ServerToolCalls  []json.RawMessage `json:"server_tool_calls,omitempty"`
	Annotations      json.RawMessage   `json:"annotations,omitempty"`
}

type wireError struct {
	Type    string `json:"type"`
	Code    any    `json:"code"`
	Message string `json:"message"`
}

type errorResponse struct {
	Error wireError `json:"error"`
}
