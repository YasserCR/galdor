// Package kit holds what the showcase programs share: picking a
// scripted or a live model, scripting a model in Go, and recording a
// model's calls as a replay fixture.
package kit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/replay"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/providerset"
)

// ScriptedModel is the model ID scripted providers answer to.
const ScriptedModel = "scripted-1"

// Model returns the provider and model ID a showcase runs on.
//
// When LLM_PROVIDER is set it builds that provider with
// providerset.FromEnv (LLM_API_KEY, LLM_BASE_URL and LLM_HTTP_TIMEOUT
// apply), retries its rate limits and server errors, and takes the
// model ID from LLM_MODEL. Otherwise it returns
// scripted, which answers to ScriptedModel.
func Model(scripted provider.Provider) (provider.Provider, string, error) {
	if os.Getenv("LLM_PROVIDER") == "" {
		return scripted, ScriptedModel, nil
	}
	model := os.Getenv("LLM_MODEL")
	if model == "" {
		return nil, "", errors.New("LLM_PROVIDER is set but LLM_MODEL is not")
	}
	p, err := providerset.FromEnv()
	if err != nil {
		return nil, "", err
	}
	return provider.Retry(p, liveRetry), model, nil
}

// liveRetry retries a live model's rate limits and server errors, so a
// passing overload does not end a run. A provider that asks for a wait
// of up to a minute, as free tiers do, gets it.
var liveRetry = provider.RetryConfig{MaxAttempts: 5, MaxDelay: time.Minute}

// Live reports whether Model returns a live provider.
func Live() bool { return os.Getenv("LLM_PROVIDER") != "" }

// Script is a provider whose replies come from a Go function. It stands
// in for a model so a showcase runs offline and the same way each time.
type Script func(req provider.Request) (*provider.Response, error)

// Name implements provider.Provider.
func (Script) Name() string { return "scripted" }

// Capabilities implements provider.Provider.
func (Script) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true}
}

// Generate implements provider.Provider.
func (s Script) Generate(_ context.Context, req provider.Request) (*provider.Response, error) {
	resp, err := s(req)
	if err != nil {
		return nil, err
	}
	resp.Model = req.Model
	if resp.StopReason == "" {
		resp.StopReason = schema.StopReasonEndTurn
	}
	// A rough token count, so usage and budgets have something to show.
	in := 0
	for _, m := range req.Messages {
		in += len(m.Text()) / 4
	}
	resp.Usage = schema.Usage{InputTokens: in, OutputTokens: len(resp.Message.Text())/4 + 8}
	return resp, nil
}

// Stream implements provider.Provider. Scripts do not stream.
func (Script) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}

// Reply is a final text answer.
func Reply(text string) *provider.Response {
	return &provider.Response{Message: schema.AssistantMessage(text)}
}

// Call is an answer that calls one tool.
func Call(id, name string, args any) *provider.Response {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err) // scripts pass literal maps and structs
	}
	return &provider.Response{
		Message: schema.Message{
			Role:      schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{ID: id, Name: name, Arguments: raw}},
		},
		StopReason: schema.StopReasonToolUse,
	}
}

// Recorder wraps a provider and keeps each call it serves, so a run on
// a live model can be saved as a replay fixture.
//
// It does not stream: callers fall back to Generate, which is what the
// replay provider serves.
type Recorder struct {
	inner provider.Provider

	mu    sync.Mutex
	calls []replay.RecordedCall
}

// Record wraps p.
func Record(p provider.Provider) *Recorder { return &Recorder{inner: p} }

// Name implements provider.Provider.
func (r *Recorder) Name() string { return r.inner.Name() }

// Capabilities implements provider.Provider.
func (r *Recorder) Capabilities() provider.Capabilities {
	c := r.inner.Capabilities()
	c.Streaming = false
	return c
}

// Generate implements provider.Provider.
func (r *Recorder) Generate(ctx context.Context, req provider.Request) (*provider.Response, error) {
	resp, err := r.inner.Generate(ctx, req)
	if err != nil {
		return nil, err
	}
	// Replay needs the message, not the provider's raw payload or its
	// response ID, which only tie the fixture to an account.
	kept := *resp
	kept.ProviderRaw, kept.ID = nil, ""
	r.mu.Lock()
	r.calls = append(r.calls, replay.RecordedCall{
		Model:         req.Model,
		Prompt:        slices.Clone(req.Messages),
		Tools:         slices.Clone(req.Tools),
		ToolChoice:    req.ToolChoice,
		ProviderTools: slices.Clone(req.ProviderTools),
		Response:      &kept,
	})
	r.mu.Unlock()
	return resp, nil
}

// Stream implements provider.Provider.
func (r *Recorder) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, provider.ErrUnsupported
}

// Len returns the number of calls recorded so far.
func (r *Recorder) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

// Save writes the recorded calls to path as a replay fixture.
func (r *Recorder) Save(path, note string) error {
	r.mu.Lock()
	calls := slices.Clone(r.calls)
	r.mu.Unlock()
	if err := replay.SaveToFile(replay.Recording{
		Version: replay.CurrentFixtureVersion,
		Note:    note,
		Calls:   calls,
	}, path); err != nil {
		return fmt.Errorf("save fixture: %w", err)
	}
	return nil
}

// Replay loads a fixture written by Save and serves it back. Calls are
// matched by their prompt, so cases may run in any order.
func Replay(path string) (*replay.Provider, error) {
	rec, err := replay.LoadFromFile(path)
	if err != nil {
		return nil, err
	}
	return replay.NewProvider(rec.Calls, replay.ModeLenient), nil
}
