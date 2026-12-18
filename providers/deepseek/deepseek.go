package deepseek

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
const providerName = "deepseek"

// defaultBaseURL is DeepSeek's API endpoint.
const defaultBaseURL = "https://api.deepseek.com"

// Config configures a Provider. APIKey is required.
type Config struct {
	// APIKey authenticates against the DeepSeek API. Required.
	APIKey string

	// BaseURL overrides the API endpoint. Defaults to
	// https://api.deepseek.com.
	BaseURL string

	// HTTPClient is the transport used for requests. If nil, a client
	// that bounds connection setup and time to first byte, but not the
	// length of a streamed reply, is used.
	HTTPClient *http.Client

	// UserAgent is appended to the default user-agent string when
	// non-empty.
	UserAgent string
}

// Provider is the DeepSeek adapter over its native Chat Completions API.
// Safe for concurrent use.
type Provider struct {
	apiKey     string
	baseURL    string
	httpClient *http.Client
	userAgent  string
}

// New constructs a Provider from cfg. Returns an error if APIKey is
// empty.
func New(cfg Config) (*Provider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, errors.New("deepseek: APIKey is required")
	}
	p := &Provider{
		apiKey:     cfg.APIKey,
		baseURL:    strings.TrimRight(cfg.BaseURL, "/"),
		httpClient: cfg.HTTPClient,
		userAgent:  cfg.UserAgent,
	}
	if p.baseURL == "" {
		p.baseURL = defaultBaseURL
	}
	if p.httpClient == nil {
		p.httpClient = streamSafeHTTPClient(defaultResponseHeaderTimeout)
	}
	return p, nil
}

// Name implements provider.Provider.
func (p *Provider) Name() string { return providerName }

// Capabilities implements provider.Provider.
//
// PromptCaching is false: DeepSeek caches prompt prefixes on its own, so
// a request carrying schema.CacheControl is rejected as unsupported; cache
// hits are reported in Usage.CacheReadTokens. StructuredOutput covers JSON object output; a
// JSON schema is sent as an instruction (see buildRequest). VisionInput
// and ProviderTools depend on the model: deepseek-flash takes images and
// runs web tools.
func (p *Provider) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Streaming:        true,
		ToolCalling:      true,
		StructuredOutput: true,
		VisionInput:      true,
		Reasoning:        true,
		ProviderTools:    true,
		MaxContextTokens: 1_000_000,
	}
}

func (p *Provider) newRequest(ctx context.Context, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/chat/completions", body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("authorization", "Bearer "+p.apiKey)
	req.Header.Set("content-type", "application/json")
	ua := "galdor-deepseek/0.1"
	if p.userAgent != "" {
		ua += " " + p.userAgent
	}
	req.Header.Set("user-agent", ua)
	return req, nil
}

// String reports a developer-friendly description without the key.
func (p *Provider) String() string {
	return fmt.Sprintf("deepseek.Provider{baseURL=%q}", p.baseURL)
}

var _ provider.Provider = (*Provider)(nil)
