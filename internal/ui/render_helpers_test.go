package ui

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/YasserCR/galdor/internal/store"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestBuildSpanTree_SortsSiblingsAndRootsByStart(t *testing.T) {
	t.Parallel()
	spans := []store.Span{
		{SpanID: "root-late", Name: "root", StartTimeUnixNano: 500, EndTimeUnixNano: 600},
		{SpanID: "root", Name: "root", StartTimeUnixNano: 0, EndTimeUnixNano: 400},
		{SpanID: "c-late", ParentSpanID: "root", Name: "c", StartTimeUnixNano: 300, EndTimeUnixNano: 350, StatusCode: "error"},
		{SpanID: "c-early", ParentSpanID: "root", Name: "c", StartTimeUnixNano: 100, EndTimeUnixNano: 150},
		{SpanID: "c-mid", ParentSpanID: "root", Name: "c", StartTimeUnixNano: 200, EndTimeUnixNano: 250},
		// Parent not in the set: promoted to a root.
		{SpanID: "stray", ParentSpanID: "missing", Name: "s", StartTimeUnixNano: 450, EndTimeUnixNano: 460},
	}
	roots, total, errs := buildSpanTree(spans, "run-x")
	if total != 6 || errs != 1 {
		t.Errorf("total, errors = %d, %d; want 6, 1", total, errs)
	}
	rootIDs := make([]string, 0, len(roots))
	for _, r := range roots {
		rootIDs = append(rootIDs, r.SpanID)
		if r.RunID != "run-x" {
			t.Errorf("node %s RunID = %q, want run-x", r.SpanID, r.RunID)
		}
	}
	if want := []string{"root", "stray", "root-late"}; !reflect.DeepEqual(rootIDs, want) {
		t.Errorf("roots = %v, want %v", rootIDs, want)
	}
	kids := make([]string, 0, len(roots[0].Children))
	for _, c := range roots[0].Children {
		kids = append(kids, c.SpanID)
	}
	if want := []string{"c-early", "c-mid", "c-late"}; !reflect.DeepEqual(kids, want) {
		t.Errorf("children = %v, want %v", kids, want)
	}
	if late := roots[0].Children[2]; late.StatusOK || late.Status != "error" {
		t.Errorf("error child status = %q ok=%v", late.Status, late.StatusOK)
	}
}

func TestBuildTimeline_WindowCoversAllSpans(t *testing.T) {
	t.Parallel()
	// The second span starts before and ends after the first one, so
	// the time window must be taken across every span.
	tl := buildTimeline([]store.Span{
		{SpanID: "inner", Name: "galdor.inner", StartTimeUnixNano: 1100, EndTimeUnixNano: 1200},
		{SpanID: "outer", Name: "galdor.outer", StartTimeUnixNano: 1000, EndTimeUnixNano: 1300},
	})
	if len(tl.Bars) != 2 {
		t.Fatalf("bars = %d, want 2", len(tl.Bars))
	}
	outer, inner := tl.Bars[0], tl.Bars[1]
	if outer.SpanID != "outer" || outer.X != 300 || outer.W != 700 {
		t.Errorf("outer bar = %+v, want X=300 W=700", outer)
	}
	if inner.SpanID != "inner" || inner.X != 300+700*100/300 || inner.W != 700*100/300 {
		t.Errorf("inner bar = %+v", inner)
	}
	if outer.Name != "outer" || outer.Tooltip != "galdor.outer · 300ns" {
		t.Errorf("outer name/tooltip = %q / %q", outer.Name, outer.Tooltip)
	}
	if len(tl.Ticks) != 7 || tl.Ticks[0].Label != "0" || tl.Ticks[6].X != tl.Width || tl.Ticks[6].Label != "300ns" {
		t.Errorf("ticks = %+v", tl.Ticks)
	}
	if want := tl.HeaderH + 2*tl.RowHeight + 12; tl.Height != want {
		t.Errorf("height = %d, want %d", tl.Height, want)
	}
}

func TestBuildTimeline_BarsStayInsideChart(t *testing.T) {
	t.Parallel()
	cases := map[string][]store.Span{
		"zero-length run": {{SpanID: "a", StartTimeUnixNano: 5, EndTimeUnixNano: 5}},
		"instant span at the window end": {
			{SpanID: "root", StartTimeUnixNano: 0, EndTimeUnixNano: 100},
			{SpanID: "tail", ParentSpanID: "root", StartTimeUnixNano: 100, EndTimeUnixNano: 100},
		},
	}
	for name, spans := range cases {
		tl := buildTimeline(spans)
		if len(tl.Bars) != len(spans) {
			t.Fatalf("%s: bars = %d, want %d", name, len(tl.Bars), len(spans))
		}
		for _, b := range tl.Bars {
			if b.X < tl.LabelWidth || b.X+b.W > tl.Width || b.W < 0 {
				t.Errorf("%s: bar %s = X %d W %d, outside [%d, %d]", name, b.SpanID, b.X, b.W, tl.LabelWidth, tl.Width)
			}
		}
	}
	// A zero-length run still draws its single span at the minimum width.
	if tl := buildTimeline(cases["zero-length run"]); tl.Bars[0].W != 2 {
		t.Errorf("zero-length bar width = %d, want 2", tl.Bars[0].W)
	}
}

func TestBuildTimeline_DeepNestingClampsLabelIndent(t *testing.T) {
	t.Parallel()
	const depth = 25
	spans := make([]store.Span, depth)
	for i := range spans {
		spans[i] = store.Span{SpanID: string(rune('a' + i)), StartTimeUnixNano: int64(i + 1), EndTimeUnixNano: 100}
		if i > 0 {
			spans[i].ParentSpanID = spans[i-1].SpanID
		}
	}
	tl := buildTimeline(spans)
	if len(tl.Bars) != depth {
		t.Fatalf("bars = %d, want %d", len(tl.Bars), depth)
	}
	if tl.Bars[0].LabelX != 10 || tl.Bars[1].LabelX != 24 {
		t.Errorf("indent = %d, %d; want 10, 24", tl.Bars[0].LabelX, tl.Bars[1].LabelX)
	}
	limit := tl.LabelWidth - 48
	for i, b := range tl.Bars {
		if b.LabelX > limit {
			t.Errorf("bar %d LabelX = %d exceeds %d", i, b.LabelX, limit)
		}
	}
	if last := tl.Bars[depth-1].LabelX; last != limit {
		t.Errorf("deepest LabelX = %d, want the clamp %d", last, limit)
	}
}

func TestBuildTimeline_TruncatesLongLabels(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("é", 40)
	tl := buildTimeline([]store.Span{{SpanID: "a", StartTimeUnixNano: 1, EndTimeUnixNano: 2,
		Attributes: map[string]any{"galdor.span.label": label}}})
	got := tl.Bars[0].Label
	if utf8.RuneCountInString(got) != 28 || !strings.HasSuffix(got, "…") || !strings.HasPrefix(label, strings.TrimSuffix(got, "…")) {
		t.Errorf("label = %q, want 27 runes of the original plus an ellipsis", got)
	}
}

func TestTruncLabel(t *testing.T) {
	t.Parallel()
	exact := strings.Repeat("x", 28)
	cases := map[string]string{
		"":                       "",
		"short":                  "short",
		exact:                    exact,
		strings.Repeat("y", 29):  strings.Repeat("y", 27) + "…",
		strings.Repeat("ñ", 100): strings.Repeat("ñ", 27) + "…",
	}
	for in, want := range cases {
		if got := truncLabel(in); got != want {
			t.Errorf("truncLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatAttrValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   any
		want string
	}{
		{"text", "text"},
		{true, "true"},
		{false, "false"},
		{float64(42), "42"},
		{2.5, "2.5"},
		{float64(-3), "-3"},
		{nil, ""},
		{[]any{float64(1), "a"}, `[1,"a"]`},
		{map[string]any{"k": "v"}, `{"k":"v"}`},
		{complex(1, 2), "(1+2i)"}, // not JSON-encodable: falls back to %v
	}
	for _, c := range cases {
		if got := formatAttrValue(c.in); got != c.want {
			t.Errorf("formatAttrValue(%#v) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDisplayStatus(t *testing.T) {
	t.Parallel()
	cases := map[string]string{"": "·", "unset": "·", "ok": "ok", "error": "error"}
	for in, want := range cases {
		if got := displayStatus(in); got != want {
			t.Errorf("displayStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatDuration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   int64
		want string
	}{
		{0, "—"},
		{-5, "—"},
		{999, "999ns"},
		{1500, "1.5µs"},
		{2_500_000, "2.5ms"},
		{3_210_000_000, "3.21s"},
	}
	for _, c := range cases {
		if got := formatDuration(c.in); got != c.want {
			t.Errorf("formatDuration(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFormatTimestamp(t *testing.T) {
	t.Parallel()
	if got := formatTimestamp(0); got != "—" {
		t.Errorf("formatTimestamp(0) = %q, want —", got)
	}
	ts := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	got := formatTimestamp(ts.UnixNano())
	parsed, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("formatTimestamp output %q is not RFC 3339: %v", got, err)
	}
	if !parsed.Equal(ts) {
		t.Errorf("formatTimestamp round-trip = %v, want %v", parsed, ts)
	}
}

func TestShortIDTemplateFunc(t *testing.T) {
	t.Parallel()
	shortID, ok := templateFuncs()["shortID"].(func(string) string)
	if !ok {
		t.Fatal("shortID template func missing or of the wrong type")
	}
	cases := map[string]string{
		"":                                 "",
		"abc":                              "abc",
		"0123456789ab":                     "0123456789ab",
		"0123456789abcdef0123456789abcdef": "01234567…cdef",
	}
	for in, want := range cases {
		if got := shortID(in); got != want {
			t.Errorf("shortID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExtractExtras(t *testing.T) {
	t.Parallel()
	sp := store.Span{Attributes: map[string]any{
		"galdor.span.label":          "classify",
		"galdor.node.name":           "model",
		"gen_ai.provider.name":       "anthropic",
		"galdor.provider.name":       "legacy-ignored",
		"gen_ai.request.model":       "claude-haiku-4-5",
		"gen_ai.tool.name":           "search",
		"gen_ai.usage.input_tokens":  float64(12),
		"gen_ai.usage.output_tokens": float64(3),
	}}
	want := []spanExtra{
		{"label", "classify"}, {"node", "model"}, {"provider", "anthropic"},
		{"model", "claude-haiku-4-5"}, {"tool", "search"}, {"in", "12"}, {"out", "3"},
	}
	if got := extractExtras(sp); !reflect.DeepEqual(got, want) {
		t.Errorf("extractExtras = %+v, want %+v", got, want)
	}

	// Legacy provider attribute, empty strings and zero token counts.
	legacy := store.Span{Attributes: map[string]any{
		"galdor.provider.name":       "openai",
		"galdor.node.name":           "",
		"gen_ai.usage.input_tokens":  float64(0),
		"gen_ai.usage.output_tokens": "7", // not a number: ignored
	}}
	if got, want := extractExtras(legacy), []spanExtra{{"provider", "openai"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("legacy extractExtras = %+v, want %+v", got, want)
	}
	if got := extractExtras(store.Span{}); got != nil {
		t.Errorf("extractExtras of a bare span = %+v, want nil", got)
	}
}

func TestIntAndStringAttrHelpers(t *testing.T) {
	t.Parallel()
	attrs := map[string]any{
		"int":     7,
		"int64":   int64(8),
		"float":   float64(9.9),
		"string":  "10",
		"zero":    float64(0),
		"present": "yes",
		"empty":   "",
	}
	intCases := map[string]int{"int": 7, "int64": 8, "float": 9, "string": 0, "missing": 0}
	for k, want := range intCases {
		if got := intAttr(attrs, k); got != want {
			t.Errorf("intAttr(%q) = %d, want %d", k, got, want)
		}
	}
	// firstInt takes the first key that is present, even when its value is 0.
	if got := firstInt(attrs, "missing", "zero", "int"); got != 0 {
		t.Errorf("firstInt = %d, want 0 from the present zero key", got)
	}
	if got := firstInt(attrs, "missing", "int64"); got != 8 {
		t.Errorf("firstInt = %d, want 8", got)
	}
	if got := firstInt(attrs, "missing", "also-missing"); got != 0 {
		t.Errorf("firstInt with no keys present = %d, want 0", got)
	}
	// firstString skips empty and non-string values.
	if got := firstString(attrs, "empty", "int", "present"); got != "yes" {
		t.Errorf("firstString = %q, want yes", got)
	}
	if got := firstString(attrs, "missing"); got != "" {
		t.Errorf("firstString with no match = %q, want empty", got)
	}
	if got := firstNonEmpty("", "", "c"); got != "c" {
		t.Errorf("firstNonEmpty = %q, want c", got)
	}
	if got := firstNonEmpty("", ""); got != "" {
		t.Errorf("firstNonEmpty of empties = %q, want empty", got)
	}
}

func TestRenderTurn_Shapes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		msg           schema.Message
		wantText      string
		wantReasoning string
	}{
		{
			name: "text then tool calls",
			msg: schema.Message{
				Role:    schema.RoleAssistant,
				Content: []schema.ContentPart{schema.TextPart("checking")},
				ToolCalls: []schema.ToolCall{
					{ID: "c1", Name: "add", Arguments: json.RawMessage(`{"a":1}`)},
					{ID: "c2", Name: "ping"},
				},
			},
			wantText: "checking\n→ add({\"a\":1})\n→ ping({})",
		},
		{
			name:     "tool result after a call",
			msg:      schema.Message{Role: schema.RoleTool, ToolCalls: []schema.ToolCall{{Name: "now"}}, ToolCallID: "c9"},
			wantText: "→ now({})\n← result for c9",
		},
		{
			name: "several reasoning parts",
			msg: schema.Message{Role: schema.RoleAssistant, Content: []schema.ContentPart{
				schema.ThinkingPart("first"), schema.ThinkingPart(""), schema.ThinkingPart("second"), schema.TextPart("done"),
			}},
			wantText:      "done",
			wantReasoning: "first\nsecond",
		},
	}
	for _, c := range cases {
		got := renderTurn(c.msg)
		if got.Role != string(c.msg.Role) || got.Text != c.wantText || got.Reasoning != c.wantReasoning {
			t.Errorf("%s: renderTurn = %+v, want text %q reasoning %q", c.name, got, c.wantText, c.wantReasoning)
		}
	}
}

func TestRenderMessages_ToolCalls(t *testing.T) {
	t.Parallel()
	msgs := renderMessages([]schema.Message{
		{Role: schema.RoleUser, Content: []schema.ContentPart{schema.TextPart("hi"), schema.TextPart("")}},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "c1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)},
		}},
	})
	want := []renderedMessage{
		{Role: "user", TextParts: []string{"hi"}},
		{Role: "assistant", ToolCalls: []renderedToolCall{{ID: "c1", Name: "lookup", Arguments: `{"q":"x"}`}}},
	}
	if !reflect.DeepEqual(msgs, want) {
		t.Errorf("renderMessages = %+v, want %+v", msgs, want)
	}
}
