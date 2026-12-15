package observability

// Attribute keys. Everything under gen_ai.* and error.type is a key the
// OpenTelemetry GenAI semantic conventions define, used with the meaning
// and value shape they give it. galdor-specific dimensions (run ID, node
// name, step counter) are namespaced under galdor.*.
//
// Reference: https://github.com/open-telemetry/semantic-conventions-genai
// (v1.45.0).
const (
	AttrGenAIOperationName = "gen_ai.operation.name" // "chat", "execute_tool", "invoke_agent", "invoke_workflow"
	AttrGenAIProviderName  = "gen_ai.provider.name"  // "anthropic", "openai", "gcp.gemini", "aws.bedrock", ...

	AttrGenAIRequestModel         = "gen_ai.request.model"
	AttrGenAIRequestMaxTokens     = "gen_ai.request.max_tokens" /* #nosec G101 -- OTel semconv attribute name, not a credential */
	AttrGenAIRequestTemperature   = "gen_ai.request.temperature"
	AttrGenAIRequestTopP          = "gen_ai.request.top_p"
	AttrGenAIRequestStopSequences = "gen_ai.request.stop_sequences"
	AttrGenAIOutputType           = "gen_ai.output.type" // "text" or "json"

	AttrGenAIResponseID     = "gen_ai.response.id"
	AttrGenAIResponseModel  = "gen_ai.response.model"
	AttrGenAIResponseFinish = "gen_ai.response.finish_reasons" // []string: "stop", "length", "tool_call", "content_filter"
	// AttrGenAIResponseTimeToFirstChunk is the seconds from the start of a
	// streamed call to its first chunk of output.
	AttrGenAIResponseTimeToFirstChunk = "gen_ai.response.time_to_first_chunk"

	// gosec G101 sees "tokens" in these identifiers and flags them as
	// potential credentials. They are OpenTelemetry semantic-convention
	// attribute names, not secrets.
	AttrGenAIUsageInputTokens           = "gen_ai.usage.input_tokens"             /* #nosec G101 -- OTel semconv attribute name, not a credential */
	AttrGenAIUsageOutputTokens          = "gen_ai.usage.output_tokens"            /* #nosec G101 -- OTel semconv attribute name, not a credential */
	AttrGenAIUsageCacheReadInputTokens  = "gen_ai.usage.cache_read.input_tokens"  /* #nosec G101 -- OTel semconv attribute name, not a credential */
	AttrGenAIUsageCacheWriteInputTokens = "gen_ai.usage.cache_write.input_tokens" /* #nosec G101 -- OTel semconv attribute name, not a credential */
	AttrGenAIUsageReasoningOutputTokens = "gen_ai.usage.reasoning.output_tokens"  /* #nosec G101 -- OTel semconv attribute name, not a credential */
	AttrGenAITokenModality              = "gen_ai.token.modality"                 /* #nosec G101 -- OTel semconv attribute name, not a credential */

	// Content, JSON-encoded in the conventions' message format and
	// recorded only with WithCaptureContent. galdor adds the properties
	// the format leaves open (a part's "signature", a message's
	// "cache_control") so a recorded request can be rebuilt exactly,
	// which replay relies on.
	AttrGenAIInputMessages   = "gen_ai.input.messages"
	AttrGenAIOutputMessages  = "gen_ai.output.messages"
	AttrGenAIToolDefinitions = "gen_ai.tool.definitions"

	AttrGenAIToolName          = "gen_ai.tool.name"
	AttrGenAIToolType          = "gen_ai.tool.type"
	AttrGenAIToolDescription   = "gen_ai.tool.description"
	AttrGenAIToolCallID        = "gen_ai.tool.call.id"
	AttrGenAIToolCallArguments = "gen_ai.tool.call.arguments" // WithCaptureContent only
	AttrGenAIToolCallResult    = "gen_ai.tool.call.result"    // WithCaptureContent only

	AttrGenAIAgentName        = "gen_ai.agent.name"
	AttrGenAIAgentDescription = "gen_ai.agent.description"

	// AttrErrorType is a low-cardinality name for the failure, set on
	// spans and metrics of operations that ended in error.
	AttrErrorType = "error.type"

	// galdor.* — framework-specific dimensions.
	AttrGaldorRunID     = "galdor.run.id"
	AttrGaldorNode      = "galdor.node.name"
	AttrGaldorStep      = "galdor.step"
	AttrGaldorStateGo   = "galdor.state.type" // Go type name of the graph state
	AttrGaldorStreaming = "galdor.provider.streaming"
	AttrGaldorSpanLabel = "galdor.span.label" // optional human-readable label set via WithSpanLabel
	// AttrGaldorStopReason is galdor's normalized stop reason
	// (schema.StopReason), which replay reads back.
	AttrGaldorStopReason = "galdor.response.stop_reason"
	// AttrGaldorToolChoice is the request's tool choice, recorded with
	// WithCaptureContent; the conventions define no attribute for it and
	// replay needs it.
	AttrGaldorToolChoice = "galdor.request.tool_choice"
	// AttrGaldorProviderTools is the request's provider tools as JSON,
	// recorded with WithCaptureContent; replay folds them into its
	// fingerprint.
	AttrGaldorProviderTools = "galdor.request.provider_tools"
	// AttrGaldorUsageWebSearches counts the web searches a provider tool
	// ran for the reply (schema.Usage.WebSearches).
	AttrGaldorUsageWebSearches = "galdor.usage.web_searches"
	AttrGaldorToolInputSize    = "galdor.tool.input_size_bytes"
	AttrGaldorToolOutputSize   = "galdor.tool.output_size_bytes"
)

// Values of gen_ai.operation.name emitted by this package.
const (
	OperationChat           = "chat"
	OperationExecuteTool    = "execute_tool"
	OperationInvokeAgent    = "invoke_agent"
	OperationInvokeWorkflow = "invoke_workflow"
)

// SpanGraphNode names the span of one graph node hop. Node hops are not a
// GenAI operation, so their spans keep a galdor name. Provider, tool and
// run spans are named the way the semantic conventions say:
// "{gen_ai.operation.name} {model | tool | agent name}".
const SpanGraphNode = "galdor.graph.node"

// Span names and attributes written by galdor before it followed the
// semantic conventions. Nothing records them any more; they remain so
// code that reads stored spans can still read older runs.
const (
	// Deprecated: provider spans are named "chat {model}"; identify them
	// with OperationOf. Kept for reading older runs.
	SpanProviderGenerate = "galdor.provider.generate"
	// Deprecated: see SpanProviderGenerate.
	SpanProviderStream = "galdor.provider.stream"
	// Deprecated: tool spans are named "execute_tool {tool}"; identify
	// them with OperationOf. Kept for reading older runs.
	SpanToolExecute = "galdor.tool.execute"
	// Deprecated: run spans are named "invoke_workflow" or
	// "invoke_agent {name}"; identify them with OperationOf. Kept for
	// reading older runs.
	SpanGraphRun = "galdor.graph.run"

	// Deprecated: the request is recorded as AttrGenAIInputMessages.
	// Older runs carry a JSON []schema.Message here.
	AttrGenAIPrompt = "gen_ai.prompt"
	// Deprecated: the response is recorded as AttrGenAIOutputMessages.
	// Older runs carry a JSON schema.Message here.
	AttrGenAICompletion = "gen_ai.completion"
	// Deprecated: reasoning is recorded as reasoning parts of
	// AttrGenAIOutputMessages. Older runs carry a JSON []string here.
	AttrGenAIReasoning = "gen_ai.reasoning"
	// Deprecated: tools are recorded as AttrGenAIToolDefinitions.
	AttrGenAIRequestTools = "gen_ai.request.tools"
	// Deprecated: the tool choice is recorded as AttrGaldorToolChoice.
	AttrGenAIRequestToolChoice = "gen_ai.request.tool_choice"
	// Deprecated: the provider is recorded as AttrGenAIProviderName.
	AttrGaldorProvider = "galdor.provider.name"
	// Deprecated: the provider is recorded as AttrGenAIProviderName.
	AttrGenAISystem = "gen_ai.system"
	// Deprecated: recorded as AttrGaldorToolInputSize.
	AttrGenAIToolInputSize = "gen_ai.tool.input_size_bytes"
	// Deprecated: recorded as AttrGaldorToolOutputSize.
	AttrGenAIToolOutputSize = "gen_ai.tool.output_size_bytes"
)

// OperationOf reports the gen_ai.operation.name of a recorded span, given
// its name and attributes. Spans recorded before galdor followed the
// semantic conventions carry no operation attribute and are recognized
// by their legacy name. It returns "" for any other span.
func OperationOf(name string, attrs map[string]any) string {
	if op, ok := attrs[AttrGenAIOperationName].(string); ok && op != "" {
		return op
	}
	switch name {
	case SpanProviderGenerate, SpanProviderStream:
		return OperationChat
	case SpanToolExecute:
		return OperationExecuteTool
	case SpanGraphRun:
		return OperationInvokeWorkflow
	}
	return ""
}
