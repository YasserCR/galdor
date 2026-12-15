package anthropic

import (
	"encoding/json"

	"github.com/YasserCR/galdor/pkg/schema"
)

// Wire types mirror the Anthropic Messages API request and response shapes
// at /v1/messages. They are kept intentionally separate from galdor's
// shared schema so changes to the wire format never leak upward.

type messageRequest struct {
	Model         string            `json:"model"`
	Messages      []wireMessage     `json:"messages"`
	System        []wireSystemBlock `json:"system,omitempty"`
	MaxTokens     int               `json:"max_tokens"`
	Temperature   *float64          `json:"temperature,omitempty"`
	TopP          *float64          `json:"top_p,omitempty"`
	StopSequences []string          `json:"stop_sequences,omitempty"`
	Stream        bool              `json:"stream,omitempty"`
	Tools         []wireTool        `json:"tools,omitempty"`
	ToolChoice    *wireToolChoice   `json:"tool_choice,omitempty"`
	Thinking      *wireThinking     `json:"thinking,omitempty"`
	OutputConfig  *wireOutputConfig `json:"output_config,omitempty"`
	Metadata      *wireMetadata     `json:"metadata,omitempty"`

	// Container names the code execution sandbox to run in, so code sees
	// the files and state earlier code left.
	Container string `json:"container,omitempty"`

	// kinds maps each declared server tool's name to its kind.
	kinds map[string]schema.ProviderToolKind
}

// wireThinking configures thinking. Type "adaptive" lets the model decide
// how much to think (depth is set by output_config.effort), and Display
// "summarized" returns readable reasoning instead of empty thinking text.
// Type "enabled" is the budget form older models take: BudgetTokens caps
// the reasoning tokens and must be >= 1024 and less than max_tokens.
type wireThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"`
}

// wireOutputConfig carries the effort level and the native structured
// output format.
type wireOutputConfig struct {
	Effort string            `json:"effort,omitempty"`
	Format *wireOutputFormat `json:"format,omitempty"`
}

// wireOutputFormat constrains the reply to a JSON schema; the JSON arrives
// as the text content.
type wireOutputFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type wireSystemBlock struct {
	Type         string            `json:"type"`
	Text         string            `json:"text"`
	CacheControl *wireCacheControl `json:"cache_control,omitempty"`
}

type wireMessage struct {
	Role    string             `json:"role"`
	Content []wireContentBlock `json:"content"`
}

// wireContentBlock encodes all variants of a content block. Only the fields
// relevant to a given Type are populated.
type wireContentBlock struct {
	Type string `json:"type"`

	// type=text
	Text string `json:"text,omitempty"`

	// Citations are the sources a text block cites, after a server tool
	// such as web search supplied them. Kept in wire form: they go back
	// verbatim on the next request.
	Citations json.RawMessage `json:"citations,omitempty"`

	// type=image
	Source *wireImageSource `json:"source,omitempty"`

	// type=tool_use (assistant -> caller)
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// type=thinking (assistant -> caller): the reasoning text plus an
	// opaque signature that Anthropic requires echoed back to continue.
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`

	// type=redacted_thinking (assistant -> caller): an opaque encrypted
	// reasoning blob with no plaintext. Must be echoed back verbatim to
	// continue a Reasoning+tools loop.
	Data string `json:"data,omitempty"`

	// type=tool_result (caller -> assistant)
	ToolUseID string             `json:"tool_use_id,omitempty"`
	Content   []wireContentBlock `json:"content,omitempty"`
	IsError   bool               `json:"is_error,omitempty"`

	CacheControl *wireCacheControl `json:"cache_control,omitempty"`

	// raw is the block as the API sent it. A block with raw set is sent
	// back as is: server tool blocks carry encrypted content the API
	// requires unchanged.
	raw json.RawMessage
}

// UnmarshalJSON keeps the block's raw form alongside its decoded fields.
// A server tool result's content is not a list of blocks (it can be one
// result or error object), so content is decoded only where it is one.
func (b *wireContentBlock) UnmarshalJSON(data []byte) error {
	type plain wireContentBlock
	var v struct {
		plain
		Content json.RawMessage `json:"content,omitempty"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*b = wireContentBlock(v.plain)
	if v.Type == "tool_result" && len(v.Content) > 0 && v.Content[0] == '[' {
		if err := json.Unmarshal(v.Content, &b.Content); err != nil {
			return err
		}
	}
	b.raw = append(json.RawMessage(nil), data...)
	return nil
}

// MarshalJSON always sends a thinking block's "thinking" field, even when
// it is empty: models that omit their reasoning text return blocks with
// an empty "thinking", and the API rejects such a block sent back
// without the field.
func (b wireContentBlock) MarshalJSON() ([]byte, error) {
	type plain wireContentBlock
	if len(b.raw) > 0 {
		return withCacheControl(b.raw, b.CacheControl)
	}
	if b.Type != "thinking" {
		return json.Marshal(plain(b))
	}
	return json.Marshal(struct {
		plain
		Thinking string `json:"thinking"`
	}{plain(b), b.Thinking})
}

type wireImageSource struct {
	Type      string `json:"type"`                 // "base64" or "url"
	MediaType string `json:"media_type,omitempty"` // when Type == "base64"
	Data      string `json:"data,omitempty"`       // base64 payload
	URL       string `json:"url,omitempty"`        // when Type == "url"
}

type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`

	// native is a server tool's declaration, sent in place of the fields
	// above.
	native json.RawMessage
}

// MarshalJSON sends a server tool's declaration as is.
func (t wireTool) MarshalJSON() ([]byte, error) {
	if len(t.native) > 0 {
		return t.native, nil
	}
	type plain wireTool
	return json.Marshal(plain(t))
}

// withCacheControl returns the JSON object raw with cache_control set to
// cc, or raw itself when cc is nil.
func withCacheControl(raw json.RawMessage, cc *wireCacheControl) ([]byte, error) {
	if cc == nil {
		return raw, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	v, err := json.Marshal(cc)
	if err != nil {
		return nil, err
	}
	obj["cache_control"] = v
	return json.Marshal(obj)
}

type wireToolChoice struct {
	Type string `json:"type"` // "auto", "any", "none", "tool"
	Name string `json:"name,omitempty"`
}

type wireMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

type wireCacheControl struct {
	Type string `json:"type"` // "ephemeral"
}

// messageResponse is the body of a successful /v1/messages call (non-stream).
type messageResponse struct {
	ID           string             `json:"id"`
	Type         string             `json:"type"`
	Role         string             `json:"role"`
	Model        string             `json:"model"`
	Content      []wireContentBlock `json:"content"`
	StopReason   string             `json:"stop_reason"`
	StopSequence string             `json:"stop_sequence,omitempty"`
	Usage        wireUsage          `json:"usage"`
	Container    *wireContainer     `json:"container,omitempty"`
}

// wireContainer is the code execution sandbox a response ran code in.
type wireContainer struct {
	ID string `json:"id"`
}

type wireUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`

	// ServerToolUse counts the server tool calls billed apart from
	// tokens.
	ServerToolUse *wireServerToolUse `json:"server_tool_use,omitempty"`
}

type wireServerToolUse struct {
	WebSearchRequests int `json:"web_search_requests,omitempty"`
	WebFetchRequests  int `json:"web_fetch_requests,omitempty"`
}

// errorResponse is the body shape Anthropic returns on 4xx/5xx.
type errorResponse struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}
