package schema

import "encoding/json"

// ProviderToolKind names a kind of tool that the model provider runs on
// its own servers: Anthropic calls them server tools, OpenAI built-in
// tools, and Gemini grounding and code execution tools. The caller only
// declares the tool; the provider decides when to run it, runs it, and
// returns what it did alongside the reply.
type ProviderToolKind string

// Variants of ProviderToolKind. An adapter maps each kind to its
// provider's own tool and rejects a kind its provider does not offer.
const (
	// ProviderToolWebSearch searches the web and grounds the reply in the
	// results, citing them.
	ProviderToolWebSearch ProviderToolKind = "web_search"

	// ProviderToolWebFetch reads the pages at URLs the conversation
	// mentions or a search returned.
	ProviderToolWebFetch ProviderToolKind = "web_fetch"

	// ProviderToolCodeExecution runs code the model writes in a sandbox
	// the provider hosts.
	ProviderToolCodeExecution ProviderToolKind = "code_execution"
)

// ProviderTool declares a provider tool on a request. Kind alone selects
// the adapter's default declaration for that kind. Native replaces it
// with the provider's own declaration, to choose a tool version or set
// options galdor does not model, such as domain lists, a cap on uses or
// the user's location.
type ProviderTool struct {
	// Kind is the kind of tool. It is required, also with Native: the
	// adapter uses it to recognize the tool's calls and results.
	Kind ProviderToolKind `json:"kind"`

	// Native, when set, is the tool's declaration in the provider's wire
	// format, a JSON object sent as is in place of the adapter's default.
	// It is specific to one provider API.
	Native json.RawMessage `json:"native,omitempty"`
}

// ProviderToolContent is what a provider tool did during a reply: a call
// (ContentTypeProviderToolCall) or its result
// (ContentTypeProviderToolResult). The caller does not execute or answer
// either; they are part of the assistant's turn and go back to the same
// provider unchanged on the next request.
type ProviderToolContent struct {
	// ID pairs a call with its result.
	ID string `json:"id,omitempty"`

	// Kind is the kind of tool, or empty when the provider ran a tool
	// galdor has no kind for.
	Kind ProviderToolKind `json:"kind,omitempty"`

	// Name is the provider's own name for the tool, such as "web_search",
	// "google_search" or "deepseek_web_search".
	Name string `json:"name,omitempty"`

	// Input is the call's arguments as JSON: the query, the URL or the
	// code. Set on calls.
	Input json.RawMessage `json:"input,omitempty"`

	// Sources are the pages a search or fetch returned. Set on results.
	Sources []Source `json:"sources,omitempty"`

	// Output is the text a code execution printed. Set on results.
	Output string `json:"output,omitempty"`

	// Error is the provider's error code when the tool failed, such as
	// "max_uses_exceeded". Set on results.
	Error string `json:"error,omitempty"`

	// Container identifies the sandbox a code execution ran in, when the
	// provider keeps one across requests. The adapter sends it back so
	// later code sees the files and state earlier code left. Set on code
	// execution calls and results.
	Container string `json:"container,omitempty"`

	// Provider names the API that produced this content, such as
	// "anthropic" or "google". An adapter sends Raw back only to the API
	// it names, and leaves out content another API produced.
	Provider string `json:"provider,omitempty"`

	// Raw is the content in that API's own wire format, which it may
	// require back verbatim (it can hold encrypted page content).
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Source is a page a provider tool returned.
type Source struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`
}

// Grounding lists the sources a provider cited for a text part, after a
// provider tool such as web search fed them into the reply.
type Grounding struct {
	// Citations are the cited sources, in the order the provider gave
	// them.
	Citations []Citation `json:"citations"`

	// Provider and Raw carry the citations in that API's own wire format,
	// which it may require back verbatim; see ProviderToolContent.
	Provider string          `json:"provider,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

// Citation is one source behind a text part.
type Citation struct {
	URL   string `json:"url"`
	Title string `json:"title,omitempty"`

	// CitedText is the passage of the source the text relies on, when
	// the provider reports it.
	CitedText string `json:"cited_text,omitempty"`

	// Start and End delimit, as byte offsets into the part's Text, the
	// span the source backs. Both zero means the source backs the whole
	// part.
	Start int `json:"start,omitempty"`
	End   int `json:"end,omitempty"`
}

// ProviderToolCallPart returns a part recording a provider tool call.
func ProviderToolCallPart(c ProviderToolContent) ContentPart {
	return ContentPart{Type: ContentTypeProviderToolCall, ProviderTool: &c}
}

// ProviderToolResultPart returns a part recording a provider tool's
// result.
func ProviderToolResultPart(c ProviderToolContent) ContentPart {
	return ContentPart{Type: ContentTypeProviderToolResult, ProviderTool: &c}
}

// IsProviderTool reports whether p records a provider tool's call or
// result.
func (p ContentPart) IsProviderTool() bool {
	return p.Type == ContentTypeProviderToolCall || p.Type == ContentTypeProviderToolResult
}
