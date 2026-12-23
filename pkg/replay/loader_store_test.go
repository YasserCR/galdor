package replay_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/internal/store"
	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/replay"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Captured content in the semantic conventions' message format, as
// observability.InstrumentProvider records it.
const (
	semconvPrompt     = `[{"role":"system","parts":[{"type":"text","content":"Be brief."}]},{"role":"user","parts":[{"type":"text","content":"Weather in Lima?"}]}]`
	semconvToolCall   = `[{"role":"assistant","parts":[{"type":"tool_call","id":"c1","name":"weather","arguments":{"city":"Lima"}}]}]`
	semconvAnswer     = `[{"role":"assistant","parts":[{"type":"text","content":"Sunny."}]}]`
	semconvToolDefs   = `[{"type":"function","name":"weather","description":"Look up the weather","parameters":{"type":"object"}}]`
	semconvWebSearch  = `[{"kind":"web_search"}]`
	legacyPromptJSON  = `[{"role":"user","content":[{"type":"text","text":"hi"}]}]`
	legacyAnswerJSON  = `{"role":"assistant","content":[{"type":"text","text":"hello"}]}`
	legacyToolDefJSON = `[{"name":"search","description":"Search"}]`
)

// Span name and attributes written before galdor followed the semantic
// conventions, spelled out as older runs carry them.
const (
	legacySpanGenerate   = "galdor.provider.generate"
	legacyAttrPrompt     = "gen_ai.prompt"
	legacyAttrCompletion = "gen_ai.completion"
	legacyAttrTools      = "gen_ai.request.tools"
	legacyAttrToolChoice = "gen_ai.request.tool_choice"
)

// writeRun stores spans for runID in a fresh trace store and returns its
// path. Every span joins the same trace.
func writeRun(t *testing.T, runID string, spans ...store.Span) string {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "traces.db")
	s, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := range spans {
		spans[i].TraceID = "trace-1"
		spans[i].RunID = runID
		if spans[i].StatusCode == "" {
			spans[i].StatusCode = "ok"
		}
		if spans[i].EndTimeUnixNano == 0 {
			spans[i].EndTimeUnixNano = spans[i].StartTimeUnixNano + 1
		}
	}
	if err := s.InsertSpans(ctx, spans); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dbPath
}

// chatSpan is a provider span carrying captured content in the current
// format.
func chatSpan(id string, start int64, input, output string) store.Span {
	return store.Span{
		SpanID: id, Name: "chat m", StartTimeUnixNano: start,
		Attributes: map[string]any{
			observability.AttrGenAIOperationName:  observability.OperationChat,
			observability.AttrGenAIRequestModel:   "m",
			observability.AttrGenAIInputMessages:  input,
			observability.AttrGenAIOutputMessages: output,
		},
	}
}

func TestLoadFromStore_DecodesCurrentFormat(t *testing.T) {
	t.Parallel()
	first := chatSpan("s-first", 10, semconvPrompt, semconvToolCall)
	for k, v := range map[string]any{
		observability.AttrGenAIToolDefinitions:            semconvToolDefs,
		observability.AttrGaldorToolChoice:                "auto",
		observability.AttrGaldorProviderTools:             semconvWebSearch,
		observability.AttrGaldorStopReason:                "tool_use",
		observability.AttrGenAIResponseModel:              "m-2026-01",
		observability.AttrGenAIResponseID:                 "resp_1",
		observability.AttrGenAIUsageInputTokens:           120,
		observability.AttrGenAIUsageOutputTokens:          30,
		observability.AttrGenAIUsageCacheReadInputTokens:  100,
		observability.AttrGenAIUsageCacheWriteInputTokens: 20,
		observability.AttrGenAIUsageReasoningOutputTokens: 7,
		observability.AttrGaldorUsageWebSearches:          2,
	} {
		first.Attributes[k] = v
	}
	second := chatSpan("s-second", 30, semconvPrompt, semconvAnswer)
	// A failed call has no captured completion and is skipped.
	failed := chatSpan("s-failed", 20, semconvPrompt, "")
	failed.StatusCode = "error"
	// Non-provider spans of the run are ignored.
	tool := store.Span{SpanID: "s-tool", Name: "execute_tool weather", StartTimeUnixNano: 15,
		Attributes: map[string]any{observability.AttrGenAIOperationName: observability.OperationExecuteTool}}
	run := store.Span{SpanID: "s-run", Name: "invoke_workflow", StartTimeUnixNano: 1,
		Attributes: map[string]any{observability.AttrGenAIOperationName: observability.OperationInvokeWorkflow}}

	// Inserted out of start order: the recording follows start time.
	dbPath := writeRun(t, "run-sem", second, tool, failed, run, first)
	rec, err := replay.LoadFromStore(context.Background(), dbPath, "run-sem")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Version != replay.CurrentFixtureVersion || rec.RunID != "run-sem" {
		t.Errorf("recording metadata = %d %q", rec.Version, rec.RunID)
	}
	if len(rec.Calls) != 2 || rec.Calls[0].SpanID != "s-first" || rec.Calls[1].SpanID != "s-second" {
		t.Fatalf("calls = %+v, want s-first then s-second", rec.Calls)
	}

	got := rec.Calls[0]
	wantPrompt := []schema.Message{schema.SystemMessage("Be brief."), schema.UserMessage("Weather in Lima?")}
	if !reflect.DeepEqual(got.Prompt, wantPrompt) {
		t.Errorf("prompt = %+v", got.Prompt)
	}
	wantTools := []schema.ToolDef{{Name: "weather", Description: "Look up the weather", Schema: json.RawMessage(`{"type":"object"}`)}}
	if !reflect.DeepEqual(got.Tools, wantTools) {
		t.Errorf("tools = %+v", got.Tools)
	}
	if got.Model != "m" || got.ToolChoice != provider.ToolChoiceAuto {
		t.Errorf("model / tool choice = %q / %q", got.Model, got.ToolChoice)
	}
	if !reflect.DeepEqual(got.ProviderTools, []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}) {
		t.Errorf("provider tools = %+v", got.ProviderTools)
	}
	resp := got.Response
	if resp.StopReason != schema.StopReasonToolUse || resp.Model != "m-2026-01" || resp.ID != "resp_1" {
		t.Errorf("response identity = %q %q %q", resp.StopReason, resp.Model, resp.ID)
	}
	wantUsage := schema.Usage{InputTokens: 120, OutputTokens: 30, CacheReadTokens: 100,
		CacheCreationTokens: 20, ReasoningTokens: 7, WebSearches: 2}
	if resp.Usage != wantUsage {
		t.Errorf("usage = %+v, want %+v", resp.Usage, wantUsage)
	}
	if len(resp.Message.ToolCalls) != 1 || resp.Message.ToolCalls[0].Name != "weather" ||
		string(resp.Message.ToolCalls[0].Arguments) != `{"city":"Lima"}` {
		t.Errorf("tool calls = %+v", resp.Message.ToolCalls)
	}
	if rec.Calls[1].Response.Message.Text() != "Sunny." {
		t.Errorf("second reply = %q", rec.Calls[1].Response.Message.Text())
	}

	// The recorded call matches the live request it was made from.
	p := replay.NewProvider(rec.Calls[:1], replay.ModeStrict)
	if _, err := p.Generate(context.Background(), provider.Request{
		Model: "m", Messages: wantPrompt, Tools: wantTools,
		ToolChoice: provider.ToolChoiceAuto, ProviderTools: got.ProviderTools,
	}); err != nil {
		t.Errorf("replaying the recorded request: %v", err)
	}
}

func TestLoadFromStore_DecodesLegacyFormat(t *testing.T) {
	t.Parallel()
	dbPath := writeRun(t, "run-old", store.Span{
		SpanID: "s1", Name: legacySpanGenerate, StartTimeUnixNano: 1,
		Attributes: map[string]any{
			observability.AttrGenAIRequestModel:   "m",
			legacyAttrPrompt:                      legacyPromptJSON,
			legacyAttrCompletion:                  legacyAnswerJSON,
			legacyAttrTools:                       legacyToolDefJSON,
			legacyAttrToolChoice:                  "required",
			observability.AttrGenAIResponseFinish: "end_turn",
		},
	})
	rec, err := replay.LoadFromStore(context.Background(), dbPath, "run-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Calls) != 1 {
		t.Fatalf("calls = %d", len(rec.Calls))
	}
	got := rec.Calls[0]
	if !reflect.DeepEqual(got.Prompt, []schema.Message{schema.UserMessage("hi")}) {
		t.Errorf("prompt = %+v", got.Prompt)
	}
	if !reflect.DeepEqual(got.Tools, []schema.ToolDef{{Name: "search", Description: "Search"}}) {
		t.Errorf("tools = %+v", got.Tools)
	}
	if got.ToolChoice != provider.ToolChoiceRequired {
		t.Errorf("tool choice = %q", got.ToolChoice)
	}
	if got.Response.Message.Text() != "hello" || got.Response.StopReason != schema.StopReasonEndTurn {
		t.Errorf("response = %+v", got.Response)
	}
}

func TestLoadFromStore_Errors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "absent.db")
	corrupt := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("this is not a sqlite database, just some bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := writeRun(t, "other-run", chatSpan("s1", 1, semconvPrompt, semconvAnswer))
	toolsOnly := writeRun(t, "tools-only", store.Span{SpanID: "s1", Name: "execute_tool add", StartTimeUnixNano: 1,
		Attributes: map[string]any{observability.AttrGenAIOperationName: observability.OperationExecuteTool}})

	for _, tc := range []struct {
		name, db, run, want string
	}{
		{"empty db path", "", "r", "dbPath is empty"},
		{"empty run id", other, "", "runID is empty"},
		{"missing db", missing, "r", "open store"},
		{"corrupt db", corrupt, "r", "open store"},
		{"unknown run", other, "nope", `no spans found for run "nope"`},
		{"no provider spans", toolsOnly, "tools-only", "has no provider (chat) spans"},
	} {
		_, err := replay.LoadFromStore(ctx, tc.db, tc.run)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to contain %q", tc.name, err, tc.want)
		}
		if errors.Is(err, replay.ErrNoContent) {
			t.Errorf("%s: err = %v wraps ErrNoContent", tc.name, err)
		}
	}
}

// TestLoadFromStore_NoContent checks that a run whose provider spans carry
// no usable completion reports ErrNoContent.
func TestLoadFromStore_NoContent(t *testing.T) {
	t.Parallel()
	for name, sp := range map[string]store.Span{
		"content not captured": {SpanID: "s1", Name: "chat m", StartTimeUnixNano: 1,
			Attributes: map[string]any{observability.AttrGenAIOperationName: observability.OperationChat}},
		"empty output messages": chatSpan("s1", 1, semconvPrompt, `[]`),
		"legacy prompt only": {SpanID: "s1", Name: legacySpanGenerate, StartTimeUnixNano: 1,
			Attributes: map[string]any{legacyAttrPrompt: legacyPromptJSON}},
	} {
		dbPath := writeRun(t, "run", sp)
		_, err := replay.LoadFromStore(context.Background(), dbPath, "run")
		if !errors.Is(err, replay.ErrNoContent) {
			t.Errorf("%s: err = %v, want ErrNoContent", name, err)
		}
	}
}

// TestLoadFromStore_MalformedContent checks that content that is present
// but cannot be decoded fails the load, naming the span and the part.
func TestLoadFromStore_MalformedContent(t *testing.T) {
	t.Parallel()
	withAttr := func(sp store.Span, k, v string) store.Span {
		sp.Attributes[k] = v
		return sp
	}
	legacy := func(prompt, completion string) store.Span {
		return store.Span{SpanID: "s1", Name: legacySpanGenerate, StartTimeUnixNano: 1,
			Attributes: map[string]any{
				legacyAttrPrompt:     prompt,
				legacyAttrCompletion: completion,
			}}
	}
	for _, tc := range []struct {
		name string
		span store.Span
		want string
	}{
		{"prompt", chatSpan("s1", 1, `{"role":`, semconvAnswer), "decode prompt for span s1"},
		{"completion", chatSpan("s1", 1, semconvPrompt, `not json`), "decode completion for span s1"},
		{"tools", withAttr(chatSpan("s1", 1, semconvPrompt, semconvAnswer),
			observability.AttrGenAIToolDefinitions, `{}`), "decode tools for span s1"},
		{"provider tools", withAttr(chatSpan("s1", 1, semconvPrompt, semconvAnswer),
			observability.AttrGaldorProviderTools, `[{"kind":`), "decode provider tools for span s1"},
		{"legacy prompt", legacy(`{}`, legacyAnswerJSON), "decode prompt for span s1"},
		{"legacy completion", legacy(legacyPromptJSON, `[]`), "decode completion for span s1"},
		{"legacy tools", withAttr(legacy(legacyPromptJSON, legacyAnswerJSON),
			legacyAttrTools, `"search"`), "decode tools for span s1"},
	} {
		dbPath := writeRun(t, "run", tc.span)
		_, err := replay.LoadFromStore(context.Background(), dbPath, "run")
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to contain %q", tc.name, err, tc.want)
		}
		if errors.Is(err, replay.ErrNoContent) {
			t.Errorf("%s: malformed content reported as missing: %v", tc.name, err)
		}
	}
}
