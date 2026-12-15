package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/YasserCR/galdor/internal/store"
	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// SaveToFile writes a Recording to path as indented JSON. The
// fixture format is the Recording struct verbatim, so files written
// here can be hand-edited and re-loaded.
func SaveToFile(rec Recording, path string) error {
	if rec.Version == 0 {
		rec.Version = CurrentFixtureVersion
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("replay: marshal: %w", err)
	}
	return os.WriteFile(path, raw, 0o644) // #nosec G306 -- 0644 is correct; replay fixtures are repo-committed regression artifacts, not secrets
}

// LoadFromFile reads a Recording fixture from disk.
func LoadFromFile(path string) (Recording, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- caller-supplied fixture path; fixtures are non-secret regression artifacts
	if err != nil {
		return Recording{}, fmt.Errorf("replay: read %s: %w", path, err)
	}
	var rec Recording
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Recording{}, fmt.Errorf("replay: decode %s: %w", path, err)
	}
	if rec.Version != CurrentFixtureVersion {
		return Recording{}, fmt.Errorf("replay: fixture version %d unsupported (want %d)",
			rec.Version, CurrentFixtureVersion)
	}
	for i := range rec.Calls {
		if rec.Calls[i].Response == nil {
			return Recording{}, fmt.Errorf("replay: %s: call %d has a nil response: %w",
				path, i+1, ErrNilResponse)
		}
	}
	return rec, nil
}

// LoadFromStore reads recorded Generate calls for runID from a
// SQLite trace store, returning them in the order they were
// recorded (sorted by span start time).
//
// The store must contain spans recorded with
// observability.WithCaptureContent(true) — without prompt /
// completion bodies in the span attributes, replay is impossible.
// An ErrNoContent-wrapped error is returned in that case so callers
// can give a useful message.
func LoadFromStore(ctx context.Context, dbPath, runID string) (Recording, error) {
	if dbPath == "" {
		return Recording{}, errors.New("replay: dbPath is empty")
	}
	if runID == "" {
		return Recording{}, errors.New("replay: runID is empty")
	}
	s, err := store.OpenExisting(ctx, dbPath)
	if err != nil {
		return Recording{}, fmt.Errorf("replay: open store: %w", err)
	}
	defer func() { _ = s.Close() }()

	spans, err := s.SpansForRun(ctx, runID)
	if err != nil {
		return Recording{}, fmt.Errorf("replay: load spans: %w", err)
	}
	if len(spans) == 0 {
		return Recording{}, fmt.Errorf("replay: no spans found for run %q", runID)
	}

	rec := Recording{Version: CurrentFixtureVersion, RunID: runID}
	var providerSpans []store.Span
	for _, sp := range spans {
		// Streaming calls carry the same captured prompt/completion as
		// non-streaming ones; include both so a streamed run is replayable.
		if observability.OperationOf(sp.Name, sp.Attributes) == observability.OperationChat {
			providerSpans = append(providerSpans, sp)
		}
	}
	if len(providerSpans) == 0 {
		return Recording{}, fmt.Errorf("replay: run %q has no provider (chat) spans", runID)
	}
	sort.SliceStable(providerSpans, func(i, j int) bool {
		return providerSpans[i].StartTimeUnixNano < providerSpans[j].StartTimeUnixNano
	})

	rec.Calls = make([]RecordedCall, 0, len(providerSpans))
	for _, sp := range providerSpans {
		call, err := callFromSpan(sp)
		if err != nil {
			// A call that errored has no captured completion; skip it
			// rather than failing the whole recording.
			if errors.Is(err, ErrNoContent) {
				continue
			}
			return Recording{}, err
		}
		rec.Calls = append(rec.Calls, call)
	}
	if len(rec.Calls) == 0 {
		return Recording{}, fmt.Errorf("%w: run %q (record with observability.WithCaptureContent(true) and ensure calls succeeded)", ErrNoContent, runID)
	}
	return rec, nil
}

// ErrNoContent indicates a span lacked the captured prompt /
// completion attributes that replay needs.
var ErrNoContent = errors.New("replay: span has no captured content (run with observability.WithCaptureContent(true))")

// callFromSpan decodes one provider span into a
// RecordedCall. Returns ErrNoContent (wrapped) when the span lacks
// the captured content.
func callFromSpan(sp store.Span) (RecordedCall, error) {
	content, err := recordedContent(sp)
	if err != nil {
		return RecordedCall{}, err
	}
	resp := &provider.Response{
		Message:    content.completion,
		StopReason: recordedStopReason(sp.Attributes),
		Model:      stringAttr(sp.Attributes, observability.AttrGenAIResponseModel),
		ID:         stringAttr(sp.Attributes, observability.AttrGenAIResponseID),
		Usage: schema.Usage{
			InputTokens:         intAttr(sp.Attributes, observability.AttrGenAIUsageInputTokens),
			OutputTokens:        intAttr(sp.Attributes, observability.AttrGenAIUsageOutputTokens),
			CacheReadTokens:     intAttr(sp.Attributes, observability.AttrGenAIUsageCacheReadInputTokens),
			CacheCreationTokens: intAttr(sp.Attributes, observability.AttrGenAIUsageCacheWriteInputTokens),
			ReasoningTokens:     intAttr(sp.Attributes, observability.AttrGenAIUsageReasoningOutputTokens),
			WebSearches:         intAttr(sp.Attributes, observability.AttrGaldorUsageWebSearches),
		},
	}
	// Tools + tool_choice are folded into the fingerprint, so a fixture
	// for a tool-using agent must carry them back or it can never match
	// a live run. Absent attributes leave the zero values, which match a
	// live request that advertised no tools.
	return RecordedCall{
		SpanID:        sp.SpanID,
		Model:         stringAttr(sp.Attributes, observability.AttrGenAIRequestModel),
		Prompt:        content.prompt,
		Tools:         content.tools,
		ToolChoice:    content.toolChoice,
		ProviderTools: content.providerTools,
		Response:      resp,
	}, nil
}

// spanContent is the captured request and response of a provider span.
type spanContent struct {
	prompt        []schema.Message
	completion    schema.Message
	tools         []schema.ToolDef
	toolChoice    provider.ToolChoice
	providerTools []schema.ProviderTool
}

// recordedContent reads the captured content of a provider span: the
// semantic conventions' attributes, or the galdor attributes runs
// recorded by earlier versions carry.
func recordedContent(sp store.Span) (spanContent, error) {
	in := stringAttr(sp.Attributes, observability.AttrGenAIInputMessages)
	out := stringAttr(sp.Attributes, observability.AttrGenAIOutputMessages)
	if in == "" || out == "" {
		return legacyContent(sp)
	}
	var c spanContent
	var err error
	if c.prompt, err = observability.DecodeInputMessages(in); err != nil {
		return spanContent{}, fmt.Errorf("replay: decode prompt for span %s: %w", sp.SpanID, err)
	}
	outputs, err := observability.DecodeOutputMessages(out)
	if err != nil {
		return spanContent{}, fmt.Errorf("replay: decode completion for span %s: %w", sp.SpanID, err)
	}
	if len(outputs) == 0 {
		return spanContent{}, fmt.Errorf("%w: span %s", ErrNoContent, sp.SpanID)
	}
	c.completion = outputs[0]
	if raw := stringAttr(sp.Attributes, observability.AttrGenAIToolDefinitions); raw != "" {
		if c.tools, err = observability.DecodeToolDefinitions(raw); err != nil {
			return spanContent{}, fmt.Errorf("replay: decode tools for span %s: %w", sp.SpanID, err)
		}
	}
	c.toolChoice = provider.ToolChoice(stringAttr(sp.Attributes, observability.AttrGaldorToolChoice))
	if raw := stringAttr(sp.Attributes, observability.AttrGaldorProviderTools); raw != "" {
		if err := json.Unmarshal([]byte(raw), &c.providerTools); err != nil {
			return spanContent{}, fmt.Errorf("replay: decode provider tools for span %s: %w", sp.SpanID, err)
		}
	}
	return c, nil
}

// Attributes written by galdor before it followed the GenAI semantic
// conventions.
const (
	legacyAttrPrompt     = "gen_ai.prompt"
	legacyAttrCompletion = "gen_ai.completion"
	legacyAttrTools      = "gen_ai.request.tools"
	legacyAttrToolChoice = "gen_ai.request.tool_choice"
)

// legacyContent reads the content attributes of runs recorded before
// galdor followed the semantic conventions.
func legacyContent(sp store.Span) (spanContent, error) {
	promptRaw := stringAttr(sp.Attributes, legacyAttrPrompt)
	completionRaw := stringAttr(sp.Attributes, legacyAttrCompletion)
	if promptRaw == "" || completionRaw == "" {
		return spanContent{}, fmt.Errorf("%w: span %s", ErrNoContent, sp.SpanID)
	}
	var c spanContent
	if err := json.Unmarshal([]byte(promptRaw), &c.prompt); err != nil {
		return spanContent{}, fmt.Errorf("replay: decode prompt for span %s: %w", sp.SpanID, err)
	}
	if err := json.Unmarshal([]byte(completionRaw), &c.completion); err != nil {
		return spanContent{}, fmt.Errorf("replay: decode completion for span %s: %w", sp.SpanID, err)
	}
	if toolsRaw := stringAttr(sp.Attributes, legacyAttrTools); toolsRaw != "" {
		if err := json.Unmarshal([]byte(toolsRaw), &c.tools); err != nil {
			return spanContent{}, fmt.Errorf("replay: decode tools for span %s: %w", sp.SpanID, err)
		}
	}
	c.toolChoice = provider.ToolChoice(stringAttr(sp.Attributes, legacyAttrToolChoice))
	return c, nil
}

// stringAttr safely fetches a string attribute by key. Returns ""
// when missing or not a string.
func stringAttr(attrs map[string]any, key string) string {
	v, ok := attrs[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

// intAttr safely fetches an int-ish attribute. JSON numbers decode
// as float64; we tolerate both.
func intAttr(attrs map[string]any, key string) int {
	v, ok := attrs[key]
	if !ok {
		return 0
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

// recordedStopReason reads galdor's stop reason from a span. Recordings
// made before galdor.response.stop_reason existed carry it as the string
// value of gen_ai.response.finish_reasons.
func recordedStopReason(attrs map[string]any) schema.StopReason {
	if v := stringAttr(attrs, observability.AttrGaldorStopReason); v != "" {
		return schema.StopReason(v)
	}
	return schema.StopReason(stringAttr(attrs, observability.AttrGenAIResponseFinish))
}
