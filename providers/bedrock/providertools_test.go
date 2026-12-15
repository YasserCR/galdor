package bedrock

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Bedrock's Converse API runs no provider tools: a request that declares
// one fails before it is sent.
func TestProviderToolsUnsupported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request sent: %s", r.URL.Path)
	}))
	defer srv.Close()
	p := newTestProvider(t, srv)
	req := provider.Request{
		Model:         "m",
		Messages:      []schema.Message{schema.UserMessage("hi")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}},
	}
	if _, err := p.Generate(context.Background(), req); !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("Generate: err = %v, want ErrUnsupported", err)
	}
	if _, err := p.Stream(context.Background(), req); !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("Stream: err = %v, want ErrUnsupported", err)
	}
}
