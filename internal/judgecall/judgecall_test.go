package judgecall_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/internal/judgecall"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// stubProvider records the request it receives and answers with a fixed
// response or error.
type stubProvider struct {
	resp  *provider.Response
	err   error
	calls int
	req   provider.Request
	ctx   context.Context
}

func (s *stubProvider) Name() string                        { return "stub" }
func (s *stubProvider) Capabilities() provider.Capabilities { return provider.Capabilities{} }

func (s *stubProvider) Generate(ctx context.Context, req provider.Request) (*provider.Response, error) {
	s.calls++
	s.req = req
	s.ctx = ctx
	if s.err != nil {
		return nil, s.err
	}
	return s.resp, nil
}

func (s *stubProvider) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}

type ctxKey struct{}

func TestDo_BuildsSingleSystemPlusUserRequest(t *testing.T) {
	t.Parallel()
	p := &stubProvider{resp: &provider.Response{
		Message:    schema.AssistantMessage("PASS"),
		StopReason: schema.StopReasonEndTurn,
	}}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
	user := schema.UserMessage("is this safe?")

	reply, cut, err := judgecall.Do(ctx, p, "judge-model", "you are a judge", user, 123)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if cut {
		t.Error("cut = true for an end_turn reply")
	}
	if reply.Text() != "PASS" || reply.Role != schema.RoleAssistant {
		t.Errorf("reply = %+v, want the provider's assistant message", reply)
	}

	if p.calls != 1 {
		t.Fatalf("Generate calls = %d, want 1", p.calls)
	}
	if p.ctx.Value(ctxKey{}) != "marker" {
		t.Error("Do did not pass the caller's context to Generate")
	}
	if p.req.Model != "judge-model" {
		t.Errorf("Model = %q, want judge-model", p.req.Model)
	}
	if p.req.MaxTokens == nil || *p.req.MaxTokens != 123 {
		t.Errorf("MaxTokens = %v, want 123", p.req.MaxTokens)
	}
	want := []schema.Message{schema.SystemMessage("you are a judge"), user}
	if !reflect.DeepEqual(p.req.Messages, want) {
		t.Errorf("Messages = %+v, want %+v", p.req.Messages, want)
	}
}

func TestDo_RejectsInvalidJudge(t *testing.T) {
	t.Parallel()
	ok := &stubProvider{resp: &provider.Response{Message: schema.AssistantMessage("x")}}
	tests := []struct {
		name    string
		p       provider.Provider
		model   string
		wantErr string
	}{
		{name: "nil provider", p: nil, model: "m", wantErr: "judge provider is nil"},
		{name: "empty model", p: ok, model: "", wantErr: "judge model is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, cut, err := judgecall.Do(context.Background(), tt.p, tt.model, "sys", schema.UserMessage("u"), 10)
			if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if cut {
				t.Error("cut = true on a validation error")
			}
		})
	}
	if ok.calls != 0 {
		t.Errorf("Generate called %d times for an invalid judge", ok.calls)
	}
}

func TestDo_PropagatesProviderError(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("upstream down")
	p := &stubProvider{err: sentinel}
	reply, cut, err := judgecall.Do(context.Background(), p, "m", "sys", schema.UserMessage("u"), 10)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the provider error", err)
	}
	if errors.Is(err, judgecall.ErrTruncated) {
		t.Error("a provider error must not match ErrTruncated")
	}
	if cut || len(reply.Content) != 0 {
		t.Errorf("reply = %+v, cut = %v; want zero values on error", reply, cut)
	}
}

func TestDo_MaxTokensStop(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		reply         schema.Message
		wantErr       bool
		wantReplyText string
	}{
		{name: "no text", reply: schema.Message{Role: schema.RoleAssistant}, wantErr: true},
		{name: "whitespace only", reply: schema.AssistantMessage(" \n\t "), wantErr: true},
		{name: "partial verdict", reply: schema.AssistantMessage("Verdict: PA"), wantReplyText: "Verdict: PA"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := &stubProvider{resp: &provider.Response{Message: tt.reply, StopReason: schema.StopReasonMaxTokens}}
			reply, cut, err := judgecall.Do(context.Background(), p, "m", "sys", schema.UserMessage("u"), 64)
			if !cut {
				t.Error("cut = false for a max_tokens stop")
			}
			if tt.wantErr {
				if !errors.Is(err, judgecall.ErrTruncated) {
					t.Fatalf("err = %v, want ErrTruncated", err)
				}
				if !strings.Contains(err.Error(), "MaxTokens 64") {
					t.Errorf("err = %q, want the cap in the message", err)
				}
				if len(reply.Content) != 0 {
					t.Errorf("reply = %+v, want zero message on truncation error", reply)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, want the partial reply returned", err)
			}
			if reply.Text() != tt.wantReplyText {
				t.Errorf("reply text = %q, want %q", reply.Text(), tt.wantReplyText)
			}
		})
	}
}

func TestTruncated(t *testing.T) {
	t.Parallel()
	err := judgecall.Truncated(judgecall.DefaultMaxTokens)
	if !errors.Is(err, judgecall.ErrTruncated) {
		t.Fatalf("Truncated(...) = %v, does not match ErrTruncated", err)
	}
	want := judgecall.ErrTruncated.Error() + " (MaxTokens 2048)"
	if err.Error() != want {
		t.Errorf("Truncated(...) = %q, want %q", err.Error(), want)
	}
}
