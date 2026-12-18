package openai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
)

// providerName is the stable adapter identifier reported by Name().
const providerName = "openai"

// defaultBaseURL is the production API endpoint. It already includes the
// /v1 path segment so the adapter only needs to append /chat/completions
// — this matches the convention used by OpenAI's own client libraries
// and by every OpenAI-compatible provider's documentation.
const defaultBaseURL = "https://api.openai.com/v1"

// Config configures a Provider. APIKey is required; the rest have sensible
// defaults suitable for production use.
type Config struct {
	// APIKey authenticates against the OpenAI API. Required.
	APIKey string

	// BaseURL overrides the API endpoint. Defaults to api.openai.com.
	// Set this to point at an OpenAI-compatible provider (Groq, Together,
	// MiniMax, Mistral, etc.) — see README for known good values.
	BaseURL string

	// Name overrides the identifier this provider reports via Name() and
	// carries on every *provider.APIError it returns. Defaults to
	// "openai". Set it alongside BaseURL when pointing at an
	// OpenAI-compatible gateway (e.g. "openrouter", "groq") so errors
	// and traces name the party that actually answered instead of the
	// adapter.
	Name string

	// Organization is sent as openai-organization when non-empty.
	Organization string

	// Project is sent as openai-project when non-empty.
	Project string

	// HTTPClient is the transport used for requests. If nil, a client with
	// a 60s timeout is used. Streaming requests run on the same client but
	// rely on context cancellation rather than the client timeout.
	HTTPClient *http.Client

	// UserAgent is appended to the default user-agent string when non-empty.
	UserAgent string

	// API selects the endpoint: APIChatCompletions (the default) or
	// APIResponses. Use APIResponses for OpenAI models that need it to
	// combine function tools with reasoning; keep the default for
	// OpenAI-compatible servers, which mostly speak Chat Completions only.
	API API
}

// Provider is the OpenAI adapter, over Chat Completions or the Responses
// API. Safe for concurrent use.
type Provider struct {
	api          API
	name         string
	apiKey       string
	baseURL      string
	organization string
	project      string
	httpClient   *http.Client
	userAgent    string
}

// New constructs a Provider from cfg. Returns an error if APIKey is empty.
func New(cfg Config) (*Provider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, errors.New("openai: APIKey is required")
	}
	api := cfg.API
	switch api {
	case "":
		api = APIChatCompletions
	case APIChatCompletions, APIResponses:
	default:
		return nil, fmt.Errorf("openai: unknown API %q", cfg.API)
	}
	p := &Provider{
		api:          api,
		name:         strings.TrimSpace(cfg.Name),
		apiKey:       cfg.APIKey,
		baseURL:      cfg.BaseURL,
		organization: cfg.Organization,
		project:      cfg.Project,
		httpClient:   cfg.HTTPClient,
		userAgent:    cfg.UserAgent,
	}
	if p.name == "" {
		p.name = providerName
	}
	if p.baseURL == "" {
		p.baseURL = defaultBaseURL
	}
	p.baseURL = strings.TrimRight(p.baseURL, "/")
	if p.httpClient == nil {
		p.httpClient = streamSafeHTTPClient(defaultResponseHeaderTimeout)
	}
	return p, nil
}

// completionTokens reports whether the endpoint wants the token cap as
// max_completion_tokens: OpenAI's own API does, and rejects max_tokens on
// its newer models. Everything else that speaks this API is sent
// max_tokens, which is what the gateways understand.
func (p *Provider) completionTokens() bool {
	return strings.HasPrefix(strings.ToLower(p.baseURL), "https://api.openai.com/")
}

// Name implements provider.Provider. It reports Config.Name when one was
// set, and the adapter's own identifier ("openai") otherwise.
func (p *Provider) Name() string { return p.name }

// Capabilities implements provider.Provider.
//
// PromptCaching is reported as false because OpenAI's caching is automatic
// and does not honor schema.CacheControl hints: a request carrying one is
// rejected with provider.ErrUnsupported.
// MaxContextTokens varies by model; the reported value is a conservative
// floor across current models. Callers that need an exact context
// window should consult the model card directly.
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Streaming:        true,
		ToolCalling:      true,
		StructuredOutput: true,
		PromptCaching:    false,
		VisionInput:      true,
		Reasoning:        true,
		ProviderTools:    p.api == APIResponses,
		MaxContextTokens: 128_000,
	}
}

// newRequest builds an authenticated POST request with the standard headers.
func (p *Provider) newRequest(ctx context.Context, path string, body io.Reader) (*http.Request, error) {
	url := p.baseURL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("authorization", "Bearer "+p.apiKey)
	req.Header.Set("content-type", "application/json")
	if p.organization != "" {
		req.Header.Set("openai-organization", p.organization)
	}
	if p.project != "" {
		req.Header.Set("openai-project", p.project)
	}
	ua := "galdor-openai/0.1"
	if p.userAgent != "" {
		ua = ua + " " + p.userAgent
	}
	req.Header.Set("user-agent", ua)
	return req, nil
}

// String reports a developer-friendly description without leaking the key.
func (p *Provider) String() string {
	return fmt.Sprintf("openai.Provider{baseURL=%q}", p.baseURL)
}

// Sanity: the type must satisfy provider.Provider at compile time.
var _ provider.Provider = (*Provider)(nil)
