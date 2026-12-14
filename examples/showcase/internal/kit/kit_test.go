package kit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// TestModelRetriesALiveProvider checks that a live model's passing
// overload is retried instead of ending the run.
func TestModelRetriesALiveProvider(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded","type":"server_error"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer srv.Close()
	t.Setenv("LLM_PROVIDER", "openai")
	t.Setenv("LLM_API_KEY", "test")
	t.Setenv("LLM_BASE_URL", srv.URL)
	t.Setenv("LLM_MODEL", "m")

	p, model, err := Model(Script(nil))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.Generate(context.Background(), provider.Request{Model: model, Messages: []schema.Message{schema.UserMessage("hi")}})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if resp.Message.Text() != "ok" || calls.Load() != 2 {
		t.Fatalf("reply %q after %d calls, want \"ok\" after 2", resp.Message.Text(), calls.Load())
	}
}

// TestModelWithoutProviderIsScripted checks the offline default.
func TestModelWithoutProviderIsScripted(t *testing.T) {
	t.Setenv("LLM_PROVIDER", "")
	s := Script(func(provider.Request) (*provider.Response, error) { return Reply("x"), nil })
	p, model, err := Model(s)
	if err != nil || model != ScriptedModel || p.Name() != "scripted" {
		t.Fatalf("Model() = %v, %q, %v; want the script", p, model, err)
	}
}
