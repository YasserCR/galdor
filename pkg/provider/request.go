package provider

import "github.com/YasserCR/galdor/pkg/schema"

// Request is the provider-agnostic input for a generation call.
//
// Optional numeric parameters (Temperature, TopP, MaxTokens) are pointers
// so a caller can distinguish "unset, use provider default" from "explicit
// zero". Adapters must treat nil as "do not send".
type Request struct {
	// Model identifies the target model. Adapters validate it against
	// their known list and return ErrInvalidRequest on a mismatch.
	Model string

	// Messages is the ordered conversation history. Some providers carry
	// the system prompt out-of-band; adapters extract it from the first
	// RoleSystem message when needed.
	Messages []schema.Message

	// Tools is the set of tools the model may invoke. Ignored when the
	// provider does not advertise ToolCalling.
	Tools []schema.ToolDef

	// ToolChoice constrains how the model may use tools.
	ToolChoice ToolChoice

	// ProviderTools declares tools the provider runs itself, such as web
	// search. The model decides when to use them; their calls and results
	// come back as provider tool parts of the reply message, which must
	// go back unchanged on the next request, with the same ProviderTools.
	// Honored when the provider advertises ProviderTools; an adapter
	// rejects a kind its provider does not offer with ErrUnsupported.
	// ToolChoice applies to Tools only.
	ProviderTools []schema.ProviderTool

	// Sampling parameters.
	Temperature *float64
	TopP        *float64

	// MaxTokens caps the output length. When nil, behavior is
	// provider-dependent: OpenAI, Gemini and Bedrock let the provider's own
	// default apply (typically the model maximum), while Anthropic's API
	// REQUIRES the field, so that adapter substitutes a default
	// (anthropic.DefaultMaxTokens). Set MaxTokens explicitly for consistent
	// output limits across providers.
	MaxTokens *int

	// StopSequences are strings that, when emitted, terminate generation.
	StopSequences []string

	// ResponseFormat requests a structured output shape. nil means free-form
	// text. Honored when the provider advertises StructuredOutput.
	ResponseFormat *ResponseFormat

	// Reasoning enables the model's native reasoning / extended thinking
	// for this call. nil means "off" (the default — identical to a
	// provider that never reasoned). Honored when the provider advertises
	// Reasoning; each adapter maps the fields it understands and ignores
	// the rest (e.g. token-budget providers ignore Effort, effort-based
	// providers ignore Budget).
	Reasoning *ReasoningConfig

	// Metadata carries opaque key/value pairs forwarded to the provider
	// (e.g., user IDs for abuse tracking). Keys with no provider mapping
	// are ignored.
	Metadata map[string]string
}

// ToolChoice constrains the model's freedom to call tools.
type ToolChoice string

const (
	// ToolChoiceAuto lets the model decide. This is the default.
	ToolChoiceAuto ToolChoice = "auto"

	// ToolChoiceNone forbids tool calls; only text output is allowed.
	ToolChoiceNone ToolChoice = "none"

	// ToolChoiceRequired forces the model to call at least one tool.
	ToolChoiceRequired ToolChoice = "required"
)

// ReasoningConfig requests the model's native reasoning / extended
// thinking. Providers express reasoning differently — some take a token
// budget (Gemini 2.5, Bedrock, Claude models before 4.6), others an effort
// level (OpenAI reasoning models, Claude 4.6 and later) — so this carries
// both; each adapter uses what the target model supports and ignores the
// rest. The resulting reasoning is surfaced as schema.ContentTypeThinking
// parts on the response message.
type ReasoningConfig struct {
	// Enabled turns native reasoning on. A zero-value ReasoningConfig
	// (Enabled false) is treated as "off", same as a nil *ReasoningConfig.
	Enabled bool

	// Budget caps the reasoning tokens for budget-based models (Gemini
	// 2.5, Bedrock, Claude models before 4.6). 0 means "use the provider
	// default". Ignored by effort-based models.
	Budget int

	// Effort selects a reasoning intensity for effort-based models
	// (OpenAI reasoning models, Claude 4.6 and later). Empty means "use
	// the provider default". Ignored by budget-based models. Not every
	// model accepts every level; the provider rejects one it doesn't.
	Effort ReasoningEffort
}

// ReasoningEffort is an effort level for effort-based reasoning models.
type ReasoningEffort string

// Variants of ReasoningEffort.
const (
	ReasoningEffortLow    ReasoningEffort = "low"
	ReasoningEffortMedium ReasoningEffort = "medium"
	ReasoningEffortHigh   ReasoningEffort = "high"
	ReasoningEffortXHigh  ReasoningEffort = "xhigh"
	ReasoningEffortMax    ReasoningEffort = "max"
)

// ResponseFormat describes a desired output shape.
//
// When Type is ResponseFormatJSONSchema, Schema must be a JSON Schema
// document describing the required output. When Type is
// ResponseFormatJSONObject, the model is asked to emit any valid JSON
// object without a schema constraint.
//
// Provider notes:
//   - On Anthropic models that reject a forced tool choice (Claude Opus
//     and Sonnet 5.5+, Fable and Mythos 5.1+), JSONSchema is sent natively:
//     the JSON arrives as ordinary text in Generate and Stream, and Tools
//     and Reasoning can be combined with it. On other Anthropic models it
//     is expressed as a single forced tool, so it REPLACES any
//     Tools/ToolChoice on the same request — set one or the other, not
//     both. The structured JSON is surfaced as the message text by
//     Generate; on Stream the raw tool-call deltas are what arrives, so
//     prefer Generate (or GenerateStructured) for schema-bound output
//     there. Combining it with Reasoning.Enabled is rejected on models
//     that take a thinking budget (Claude Haiku 4.5, Opus 4.5 and older).
//   - OpenAI and Google support JSONSchema natively in both Generate and
//     Stream (the JSON arrives as ordinary text content).
type ResponseFormat struct {
	Type   ResponseFormatType
	Schema []byte
	Name   string
}

// ResponseFormatType discriminates the variants of ResponseFormat.
type ResponseFormatType string

// Variants of ResponseFormatType.
const (
	// ResponseFormatJSONObject asks the model to emit any valid JSON
	// object, without committing to a specific schema.
	ResponseFormatJSONObject ResponseFormatType = "json_object"

	// ResponseFormatJSONSchema asks the model to emit JSON matching
	// the document in ResponseFormat.Schema.
	ResponseFormatJSONSchema ResponseFormatType = "json_schema"
)
