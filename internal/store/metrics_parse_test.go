package store

import (
	"context"
	"math"
	"strings"
	"testing"
)

func TestOverallStats_EmptyStore(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	got, err := s.OverallStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != (Stats{}) {
		t.Errorf("OverallStats on empty store = %+v, want zero Stats", got)
	}
}

func TestStatsByProvider_SkipsSpansWithoutKey(t *testing.T) {
	t.Parallel()
	s := openTempStore(t)
	ctx := context.Background()
	if err := s.InsertSpans(ctx, []Span{
		{SpanID: "keyed", TraceID: "t", Name: "chat m", StartTimeUnixNano: 1, EndTimeUnixNano: 11,
			Attributes: map[string]any{"gen_ai.operation.name": "chat", "gen_ai.provider.name": "anthropic"}},
		{SpanID: "nokey", TraceID: "t", Name: "chat m", StartTimeUnixNano: 1, EndTimeUnixNano: 2,
			Attributes: map[string]any{"gen_ai.operation.name": "chat"}},
		{SpanID: "emptykey", TraceID: "t", Name: "chat m", StartTimeUnixNano: 1, EndTimeUnixNano: 2,
			Attributes: map[string]any{"gen_ai.operation.name": "chat", "gen_ai.provider.name": ""}},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.StatsByProvider(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Key != "anthropic" || rows[0].SpanCount != 1 || rows[0].LatencyMaxNs != 10 {
		t.Fatalf("StatsByProvider = %+v, want one anthropic row with 1 span of 10ns", rows)
	}
}

func TestExtractRaw_EdgeCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		json   string
		want   string
		wantOK bool
	}{
		{"whitespace after colon", `{"k": 	"v"}`, `"v"`, true},
		{"only whitespace after colon", `{"k":  `, "", false},
		{"escaped quote inside string", `{"k":"a\"b","z":1}`, `"a\"b"`, true},
		{"unterminated string", `{"k":"abc`, "", false},
		{"number followed by comma", `{"k":12,"z":1}`, "12", true},
		{"number at end of input", `{"k":12`, "12", true},
		{"empty value", `{"k":}`, "", true},
		{"missing key", `{"other":1}`, "", false},
	}
	for _, c := range cases {
		got, ok := extractRaw(c.json, "k")
		if got != c.want || ok != c.wantOK {
			t.Errorf("%s: extractRaw(%q) = %q, %v; want %q, %v", c.name, c.json, got, ok, c.want, c.wantOK)
		}
	}
}

func TestExtractInt_EdgeCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		json   string
		want   int
		wantOK bool
	}{
		{`{"k":-7}`, -7, true},
		{`{"k":0}`, 0, true},
		{`{"k":1e3}`, 1, true}, // only the leading integer digits are read
		{`{"k":true}`, 0, false},
		{`{"k":"12"}`, 0, false},
		{`{"k":-}`, 0, false},
		{`{"k":}`, 0, false},
		{`{}`, 0, false},
	}
	for _, c := range cases {
		got, ok := extractInt(c.json, "k")
		if got != c.want || ok != c.wantOK {
			t.Errorf("extractInt(%q) = %d, %v; want %d, %v", c.json, got, ok, c.want, c.wantOK)
		}
	}
}

func TestIndexOf_MatchesStringsIndex(t *testing.T) {
	t.Parallel()
	cases := [][2]string{
		{"abc", ""},
		{"", ""},
		{"a", "abc"},
		{"abc", "c"},
		{"abcabc", "ca"},
		{"abc", "x"},
	}
	for _, c := range cases {
		if got, want := indexOf(c[0], c[1]), strings.Index(c[0], c[1]); got != want {
			t.Errorf("indexOf(%q, %q) = %d, want %d", c[0], c[1], got, want)
		}
	}
}

func TestUnescapeJSONString_MalformedEscapeKeptRaw(t *testing.T) {
	t.Parallel()
	for _, in := range []string{`bad\x`, `trailing\`, `\u12`} {
		if got := unescapeJSONString(in); got != in {
			t.Errorf("unescapeJSONString(%q) = %q, want the raw input back", in, got)
		}
	}
}

// A NaN fraction slips past both range guards; the rank clamp must still
// keep the index inside the slice.
func TestPercentile_NaNStaysInBounds(t *testing.T) {
	t.Parallel()
	sorted := []int64{3, 7, 11}
	got := percentile(sorted, math.NaN())
	if got != sorted[0] && got != sorted[len(sorted)-1] {
		t.Errorf("percentile(NaN) = %d, want a clamped endpoint of %v", got, sorted)
	}
}
