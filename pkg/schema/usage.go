package schema

// Usage describes token consumption for a single Response.
//
// Fields are populated only when the provider reports them. Zero values
// mean "not reported" rather than "zero tokens"; consumers must not infer
// otherwise.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`

	// CacheCreationTokens counts input tokens written to the provider's
	// prompt cache during this request. Reported by providers that support
	// caching (Anthropic, OpenAI, Google).
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`

	// CacheReadTokens counts input tokens served from the cache.
	CacheReadTokens int `json:"cache_read_tokens,omitempty"`

	// ReasoningTokens counts output tokens the model spent reasoning.
	// They are already a subset of OutputTokens. Reported by providers
	// that break them out (OpenAI, Google).
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`

	// WebSearches counts the web searches a provider tool ran for this
	// reply, as the provider reports them; providers bill them apart from
	// tokens. Zero when no search ran or the provider does not count them.
	WebSearches int `json:"web_searches,omitempty"`
}

// Total returns the sum of input and output tokens. Cache tokens are
// already a subset of input tokens and are not added separately.
func (u Usage) Total() int { return u.InputTokens + u.OutputTokens }

// Add returns the field-by-field sum of u and o, for totaling the usage
// of several calls.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		InputTokens:         u.InputTokens + o.InputTokens,
		OutputTokens:        u.OutputTokens + o.OutputTokens,
		CacheCreationTokens: u.CacheCreationTokens + o.CacheCreationTokens,
		CacheReadTokens:     u.CacheReadTokens + o.CacheReadTokens,
		ReasoningTokens:     u.ReasoningTokens + o.ReasoningTokens,
		WebSearches:         u.WebSearches + o.WebSearches,
	}
}

// StopReason describes why generation stopped, normalized across providers.
type StopReason string

const (
	// StopReasonEndTurn means the model produced a complete reply and
	// chose to stop on its own.
	StopReasonEndTurn StopReason = "end_turn"

	// StopReasonMaxTokens means generation hit the requested or model-side
	// token limit.
	StopReasonMaxTokens StopReason = "max_tokens"

	// StopReasonToolUse means the model emitted one or more tool calls
	// and is waiting for results to continue.
	StopReasonToolUse StopReason = "tool_use"

	// StopReasonStopSequence means a configured stop sequence was emitted.
	StopReasonStopSequence StopReason = "stop_sequence"

	// StopReasonRefusal means the provider refused to produce content for
	// safety or policy reasons.
	StopReasonRefusal StopReason = "refusal"

	// StopReasonPauseTurn means the provider paused a long turn in which
	// it was running provider tools. The turn is not over: send the
	// conversation back with this reply appended, and the same provider
	// tools, to let the model continue. agent.NewReAct does so itself.
	StopReasonPauseTurn StopReason = "pause_turn"

	// StopReasonError means generation failed mid-stream. The accompanying
	// Response error carries the details.
	StopReasonError StopReason = "error"
)
