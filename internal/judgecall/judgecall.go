// Package judgecall holds the one-shot LLM-as-judge plumbing shared by
// pkg/eval and pkg/guardrail: validate the provider/model pair and run
// a single system+user Generate call. Centralizing it means judge-wide
// changes (prompt hardening, retries, request shape) land in one place
// and reach both judges.
package judgecall

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// DefaultMaxTokens is the judges' default output cap. A judge answers
// in a word or a number, but a reasoning model spends output tokens
// thinking first, and a cap that leaves no room for that ends the reply
// before it starts.
const DefaultMaxTokens = 2048

// ErrTruncated reports a judge that ran out of output tokens before it
// answered.
var ErrTruncated = errors.New("the judge ran out of output tokens before it answered; raise MaxTokens")

// Do runs one judge call — the system prompt plus a single user message,
// capped at maxTokens — and returns the judge's reply message. A reply
// cut off by the cap before it has any text is an error matching
// ErrTruncated.
func Do(ctx context.Context, p provider.Provider, model, system string, user schema.Message, maxTokens int) (schema.Message, error) {
	if p == nil {
		return schema.Message{}, errors.New("judge provider is nil")
	}
	if model == "" {
		return schema.Message{}, errors.New("judge model is empty")
	}
	resp, err := p.Generate(ctx, provider.Request{
		Model:     model,
		MaxTokens: &maxTokens,
		Messages: []schema.Message{
			schema.SystemMessage(system),
			user,
		},
	})
	if err != nil {
		return schema.Message{}, err
	}
	if resp.StopReason == schema.StopReasonMaxTokens && strings.TrimSpace(resp.Message.Text()) == "" {
		return schema.Message{}, fmt.Errorf("%w (MaxTokens %d)", ErrTruncated, maxTokens)
	}
	return resp.Message, nil
}
