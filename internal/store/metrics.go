package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
)

// Stats summarizes a slice of spans for a single grouping (overall,
// per provider, per model, ...). All counts are derived from the
// same row scan so the values are mutually consistent.
type Stats struct {
	Key          string // grouping value: "" for overall, "anthropic" / "claude-haiku-4-5" / ...
	SpanCount    int    // total spans in the group
	ErrorCount   int    // spans with status_code = 'error'
	InputTokens  int    // sum of gen_ai.usage.input_tokens, when present
	OutputTokens int    // sum of gen_ai.usage.output_tokens, when present
	LatencyP50Ns int64  // 50th percentile of (end - start), nanoseconds
	LatencyP95Ns int64
	LatencyP99Ns int64
	LatencyMaxNs int64
}

// OverallStats returns a single Stats row computed over every span
// in the store. Useful for the headline numbers in
// `galdor scry stats`.
func (s *Store) OverallStats(ctx context.Context) (Stats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, attrs_json, status_code,
		       end_time_unix_nano - start_time_unix_nano AS dur
		FROM spans`)
	if err != nil {
		return Stats{}, fmt.Errorf("store: overall stats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return foldStats(rows, "")
}

// StatsByProvider returns one Stats row per distinct provider
// (gen_ai.provider.name, or galdor.provider.name on runs recorded by
// earlier versions). Only provider spans count, so graph and tool spans
// don't dilute the latency percentiles.
func (s *Store) StatsByProvider(ctx context.Context) ([]Stats, error) {
	return s.groupedStats(ctx, "gen_ai.provider.name", "galdor.provider.name")
}

// StatsByModel returns one Stats row per distinct
// gen_ai.request.model attribute. Same exclusion semantics as
// StatsByProvider.
func (s *Store) StatsByModel(ctx context.Context) ([]Stats, error) {
	return s.groupedStats(ctx, "gen_ai.request.model", "")
}

// Names of provider spans recorded before galdor followed the GenAI
// semantic conventions; current ones are recognized by their
// gen_ai.operation.name.
var legacyProviderSpans = map[string]bool{
	"galdor.provider.generate": true,
	"galdor.provider.stream":   true,
}

// isProviderSpan reports whether a stored span is a model call.
func isProviderSpan(name, attrs string) bool {
	if op, ok := extractAttr(attrs, "gen_ai.operation.name"); ok {
		return op == "chat"
	}
	return legacyProviderSpans[name]
}

// groupedStats walks every provider span, takes the value of attrKey
// (or fallbackKey when attrKey is absent) from its attributes JSON, and
// folds the spans into per-key Stats. The fold is done in Go rather than
// SQL because computing latency percentiles in SQLite without window
// functions would require either NTILE gymnastics or a recursive CTE for
// each group; the row count we're working with here is tiny.
func (s *Store) groupedStats(ctx context.Context, attrKey, fallbackKey string) ([]Stats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, attrs_json, status_code,
		       end_time_unix_nano - start_time_unix_nano AS dur
		FROM spans`)
	if err != nil {
		return nil, fmt.Errorf("store: grouped stats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	groups := map[string][]rowSample{}
	for rows.Next() {
		var r rowSample
		if err := rows.Scan(&r.name, &r.attrs, &r.status, &r.duration); err != nil {
			return nil, err
		}
		if !isProviderSpan(r.name, r.attrs) {
			continue
		}
		key, ok := extractAttr(r.attrs, attrKey)
		if (!ok || key == "") && fallbackKey != "" {
			key, ok = extractAttr(r.attrs, fallbackKey)
		}
		if !ok || key == "" {
			continue
		}
		groups[key] = append(groups[key], r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]Stats, 0, len(groups))
	for key, samples := range groups {
		out = append(out, statsFromSamples(key, samples))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

// rowSample carries the per-span fields the rollup needs.
type rowSample struct {
	name     string
	attrs    string
	status   string
	duration int64
}

// foldStats consumes a row set and reduces it into a single Stats
// keyed by the provided key. Errors during row scan propagate.
func foldStats(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}, key string) (Stats, error) {
	var samples []rowSample
	for rows.Next() {
		var r rowSample
		if err := rows.Scan(&r.name, &r.attrs, &r.status, &r.duration); err != nil {
			return Stats{}, err
		}
		samples = append(samples, r)
	}
	if err := rows.Err(); err != nil {
		return Stats{}, err
	}
	return statsFromSamples(key, samples), nil
}

// statsFromSamples is the pure reducer used by both the overall and
// the per-group paths.
func statsFromSamples(key string, samples []rowSample) Stats {
	out := Stats{Key: key}
	if len(samples) == 0 {
		return out
	}
	durations := make([]int64, 0, len(samples))
	for _, r := range samples {
		out.SpanCount++
		if r.status == "error" {
			out.ErrorCount++
		}
		if r.duration > 0 {
			durations = append(durations, r.duration)
		}
		if in, ok := extractInt(r.attrs, "gen_ai.usage.input_tokens"); ok {
			out.InputTokens += in
		}
		if outTok, ok := extractInt(r.attrs, "gen_ai.usage.output_tokens"); ok {
			out.OutputTokens += outTok
		}
	}
	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		out.LatencyP50Ns = percentile(durations, 0.50)
		out.LatencyP95Ns = percentile(durations, 0.95)
		out.LatencyP99Ns = percentile(durations, 0.99)
		out.LatencyMaxNs = durations[len(durations)-1]
	}
	return out
}

// percentile returns the value at the given fraction of a sorted
// slice using the nearest-rank method (the simplest definition;
// matches how most ops dashboards present these numbers).
func percentile(sorted []int64, p float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[n-1]
	}
	// Nearest-rank: the smallest 1-based rank whose value is >= p of the
	// data is ceil(p*n). The old `int((n-1)*p)` truncated toward the low
	// end, so e.g. P95/P99 of two samples returned the MINIMUM.
	rank := int(math.Ceil(p * float64(n)))
	if rank < 1 {
		rank = 1
	}
	if rank > n {
		rank = n
	}
	return sorted[rank-1]
}

// SpansSince returns spans ingested after the given rowid cursor, in
// ingestion order, together with the new cursor (the largest rowid
// returned). Used by `galdor scry tail` and the dashboard's SSE feed to
// poll for new arrivals between ticks.
//
// The cursor is the rowid (ingestion order), NOT start_time: the OTel
// batch processor exports spans on END, so a long parent span (which
// starts first but ends last) is ingested in a later batch with a
// start_time already below a start-time cursor — and would be silently
// skipped. rowid is monotonic in ingestion order, so nothing is missed.
func (s *Store) SpansSince(ctx context.Context, afterRowid int64, limit int) ([]Span, int64, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT rowid, span_id, trace_id, parent_span_id, name,
		       start_time_unix_nano, end_time_unix_nano,
		       status_code, status_message, attrs_json, events_json, run_id
		FROM spans
		WHERE rowid > ?
		ORDER BY rowid ASC
		LIMIT ?`, afterRowid, limit)
	if err != nil {
		return nil, afterRowid, fmt.Errorf("store: spans since: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cursor := afterRowid
	var out []Span
	for rows.Next() {
		var rid int64
		var sp Span
		var attrs, events string
		if err := rows.Scan(
			&rid, &sp.SpanID, &sp.TraceID, &sp.ParentSpanID, &sp.Name,
			&sp.StartTimeUnixNano, &sp.EndTimeUnixNano,
			&sp.StatusCode, &sp.StatusMessage, &attrs, &events, &sp.RunID,
		); err != nil {
			return nil, afterRowid, err
		}
		if err := decodeSpanJSON(&sp, attrs, events); err != nil {
			return nil, afterRowid, err
		}
		if rid > cursor {
			cursor = rid
		}
		out = append(out, sp)
	}
	return out, cursor, rows.Err()
}

// MaxSpanRowid returns the largest rowid in the store, or 0 if empty.
// Callers use it to seed the cursor for SpansSince so they don't replay
// historical spans.
func (s *Store) MaxSpanRowid(ctx context.Context) (int64, error) {
	var v *int64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(rowid) FROM spans`).Scan(&v)
	if err != nil {
		return 0, err
	}
	if v == nil {
		return 0, nil
	}
	return *v, nil
}

// extractAttr pulls a string-valued attribute out of the raw JSON
// blob without unmarshaling the whole map. Returns ok=false if the
// key is missing or the value isn't a string.
func extractAttr(attrsJSON, key string) (string, bool) {
	v, ok := extractRaw(attrsJSON, key)
	if !ok {
		return "", false
	}
	// Trim quotes and unescape simple backslash sequences. SQLite
	// stored the JSON verbatim from json.Marshal, so quoted strings
	// are well-formed.
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		return unescapeJSONString(v[1 : len(v)-1]), true
	}
	return "", false
}

// extractInt pulls an integer-valued attribute. Falls back to
// parsing a JSON number; returns ok=false on absence or non-numeric.
func extractInt(attrsJSON, key string) (int, bool) {
	v, ok := extractRaw(attrsJSON, key)
	if !ok {
		return 0, false
	}
	// Numbers may appear as "10" or "10.0" depending on how the
	// encoder serialized them. parse the integer portion.
	n, ok := parseIntPrefix(v)
	if !ok {
		return 0, false
	}
	return n, true
}

// extractRaw scans attrsJSON for `"key":<value>` and returns
// `<value>` as a substring. Stops at the first matching key.
// Naive but allocation-free for the small attribute blobs galdor
// emits; a full json.Unmarshal would be wasteful given we only
// need one or two fields per span.
func extractRaw(attrsJSON, key string) (string, bool) {
	needle := `"` + key + `":`
	i := indexOf(attrsJSON, needle)
	if i < 0 {
		return "", false
	}
	rest := attrsJSON[i+len(needle):]
	// Skip leading whitespace.
	for len(rest) > 0 && (rest[0] == ' ' || rest[0] == '\t') {
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return "", false
	}
	if rest[0] == '"' {
		// String value: find the matching close-quote, honoring
		// escapes.
		for j := 1; j < len(rest); j++ {
			if rest[j] == '\\' {
				j++
				continue
			}
			if rest[j] == '"' {
				return rest[:j+1], true
			}
		}
		return "", false
	}
	// Non-string value: read until the next , or }.
	for j := 0; j < len(rest); j++ {
		if rest[j] == ',' || rest[j] == '}' {
			return rest[:j], true
		}
	}
	return rest, true
}

// indexOf is strings.Index inlined to keep this file allocation
// minimal — not worth a separate import for one call site.
func indexOf(haystack, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if n > len(haystack) {
		return -1
	}
	for i := 0; i+n <= len(haystack); i++ {
		if haystack[i:i+n] == needle {
			return i
		}
	}
	return -1
}

// unescapeJSONString decodes the JSON escapes in s (the raw inner content of
// a JSON string, between its quotes). It defers to encoding/json so EVERY
// escape is handled — including \uXXXX and surrogate pairs, which the old
// hand-rolled version dropped, splitting otherwise-identical stat groups
// (e.g. a model name with a non-ASCII character) into separate buckets.
func unescapeJSONString(s string) string {
	if indexOf(s, `\`) < 0 {
		return s
	}
	var out string
	if err := json.Unmarshal([]byte(`"`+s+`"`), &out); err == nil {
		return out
	}
	return s // malformed escape: fall back to the raw form rather than lose it
}

// parseIntPrefix reads a leading integer (handles negatives and a
// trailing decimal portion which it ignores).
func parseIntPrefix(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	sign := 1
	i := 0
	if s[0] == '-' {
		sign = -1
		i = 1
	}
	n := 0
	started := false
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
		started = true
	}
	if !started {
		return 0, false
	}
	return sign * n, true
}
