package openai

import "encoding/json"

// Wire types for the OpenAI Responses API at /v1/responses. They are
// separate from the Chat Completions types in wire.go: the two APIs share
// no request or response shapes.

type respRequest struct {
	Model           string          `json:"model"`
	Input           []respItem      `json:"input"`
	MaxOutputTokens *int            `json:"max_output_tokens,omitempty"`
	Temperature     *float64        `json:"temperature,omitempty"`
	TopP            *float64        `json:"top_p,omitempty"`
	Tools           []respTool      `json:"tools,omitempty"`
	ToolChoice      json.RawMessage `json:"tool_choice,omitempty"`
	Text            *respText       `json:"text,omitempty"`
	Reasoning       *respReasoning  `json:"reasoning,omitempty"`
	Store           bool            `json:"store"`
	Stream          bool            `json:"stream,omitempty"`
	Include         []string        `json:"include,omitempty"`
	User            string          `json:"user,omitempty"`
}

// respItem is one entry of the input list, and one entry of a response's
// output list. Type is empty for a role message on the way in; it is
// "message", "function_call", "function_call_output" or "reasoning"
// otherwise.
type respItem struct {
	Type string `json:"type,omitempty"`
	ID   string `json:"id,omitempty"`

	// Role messages. Content is a string or a list of respContent.
	Role    string          `json:"role,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`

	// function_call and function_call_output.
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Output    string `json:"output,omitempty"`

	// reasoning. Summary is always sent, even empty: the API requires it.
	Summary          *[]respSummary `json:"summary,omitempty"`
	EncryptedContent string         `json:"encrypted_content,omitempty"`

	// raw is the item as the API sent it. An item with raw set is sent
	// as is: a built-in tool's item goes back unchanged.
	raw json.RawMessage
}

// UnmarshalJSON keeps the item's raw form alongside its decoded fields.
func (it *respItem) UnmarshalJSON(data []byte) error {
	type plain respItem
	var v plain
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*it = respItem(v)
	it.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON sends an item that carries its raw form as is.
func (it respItem) MarshalJSON() ([]byte, error) {
	if len(it.raw) > 0 {
		return it.raw, nil
	}
	type plain respItem
	return json.Marshal(plain(it))
}

type respContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	ImageURL string `json:"image_url,omitempty"`
	Refusal  string `json:"refusal,omitempty"`

	// Annotations are an output_text's citations.
	Annotations json.RawMessage `json:"annotations,omitempty"`
}

type respSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type respTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`

	// native is a built-in tool's declaration, sent in place of the
	// fields above.
	native json.RawMessage
}

// MarshalJSON sends a built-in tool's declaration as is.
func (t respTool) MarshalJSON() ([]byte, error) {
	if len(t.native) > 0 {
		return t.native, nil
	}
	type plain respTool
	return json.Marshal(plain(t))
}

type respText struct {
	Format respFormat `json:"format"`
}

type respFormat struct {
	Type   string          `json:"type"`
	Name   string          `json:"name,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
	Strict bool            `json:"strict,omitempty"`
}

type respReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// respResponse is the body of a successful non-streaming call, and the
// response object carried by the terminal stream events.
type respResponse struct {
	ID                string           `json:"id"`
	Model             string           `json:"model"`
	Status            string           `json:"status"`
	Output            []respItem       `json:"output"`
	Usage             *respUsage       `json:"usage,omitempty"`
	IncompleteDetails *respIncomplete  `json:"incomplete_details,omitempty"`
	Error             *respErrorDetail `json:"error,omitempty"`
}

type respIncomplete struct {
	Reason string `json:"reason"`
}

type respErrorDetail struct {
	Code    flexString `json:"code"`
	Message string     `json:"message"`
}

type respUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details,omitempty"`
}

// respEvent is one streaming event. Which fields are set depends on Type.
type respEvent struct {
	Type        string        `json:"type"`
	OutputIndex int           `json:"output_index"`
	Delta       string        `json:"delta"`
	Item        *respItem     `json:"item,omitempty"`
	Response    *respResponse `json:"response,omitempty"`

	// Set on type "error".
	Code    flexString `json:"code"`
	Message string     `json:"message"`
}
