package schema

// CacheControl is a per-message hint to the provider that the prompt prefix
// up to and including this message may be cached for reuse across requests.
//
// Cache semantics are provider-specific. The Type field follows
// Anthropic's vocabulary ("ephemeral"). A provider whose capabilities
// lack PromptCaching rejects a request carrying the hint as unsupported
// (see provider.Capabilities.ValidateRequest).
type CacheControl struct {
	Type string `json:"type"`
}

// CacheTypeEphemeral is the conventional "short-lived cache" cache-control directive.
const CacheTypeEphemeral = "ephemeral"

// EphemeralCache returns a CacheControl directive for short-lived caching.
func EphemeralCache() *CacheControl {
	return &CacheControl{Type: CacheTypeEphemeral}
}
