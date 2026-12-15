package deepseek

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/YasserCR/galdor/pkg/provider"
)

// normalizeHTTPError converts a non-2xx response into a
// *provider.APIError. resp.Body is consumed and closed.
func normalizeHTTPError(resp *http.Response) error {
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	apiErr := &provider.APIError{
		Provider:   providerName,
		StatusCode: resp.StatusCode,
		Kind:       kindForStatus(resp.StatusCode),
	}
	var er errorResponse
	_ = json.Unmarshal(body, &er)
	apiErr.Message = er.Error.Message
	if apiErr.Message == "" {
		apiErr.Message = truncateBody(string(bytes.TrimSpace(body)))
	}
	if strings.Contains(strings.ToLower(apiErr.Message), "maximum context length") {
		apiErr.Kind = provider.ErrContextWindow
	}
	if v, ok := provider.ParseRetryAfter(resp.Header.Get("retry-after"), time.Now()); ok {
		apiErr.RetryAfter = v
	}
	return provider.Classify(apiErr)
}

// kindForStatus maps DeepSeek's documented status codes: 401 a bad key,
// 429 rate or concurrency limits, 500 and 503 server trouble worth a
// retry. Other 4xx, 402 (insufficient balance) among them, are requests
// that cannot succeed as sent.
func kindForStatus(code int) error {
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return provider.ErrAuth
	case code == http.StatusTooManyRequests:
		return provider.ErrRateLimited
	case code >= 500:
		return provider.ErrServer
	case code >= 400:
		return provider.ErrInvalidRequest
	default:
		return nil
	}
}

const maxErrorBodyLen = 512

func truncateBody(s string) string {
	if len(s) <= maxErrorBodyLen {
		return s
	}
	return strings.ToValidUTF8(s[:maxErrorBodyLen], "") + "... (truncated)"
}
