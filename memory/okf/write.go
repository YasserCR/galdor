package okf

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// Producer side: writing OKF back to disk. Marshal renders one concept and
// WriteBundle writes a whole Bundle (concepts plus index.md and log.md).
//
// A concept that was read from a file keeps its frontmatter text:
// MarshalConcept rewrites only the keys whose values changed and leaves
// every other line as it was (§4), and keys it does not know stay in place
// (§4.1). A concept built in code gets a fresh frontmatter block.

// ErrNoType is returned by MarshalConcept for a concept without a type: such a
// file would not be a concept (§3.2).
var ErrNoType = errors.New("okf: concept has no type")

// conceptKey describes how one defined frontmatter key is read from and
// written to a Concept.
type conceptKey struct {
	name string
	get  func(*Concept) any
	enc  func(*Concept) *yaml.Node
}

// conceptKeys are the defined keys in the order a new file lists them.
var conceptKeys = []conceptKey{
	{"type", func(c *Concept) any { return c.Type }, func(c *Concept) *yaml.Node { return strNode(c.Type) }},
	{"title", func(c *Concept) any { return c.Title }, func(c *Concept) *yaml.Node { return strNode(c.Title) }},
	{"description", func(c *Concept) any { return c.Description }, func(c *Concept) *yaml.Node { return strNode(c.Description) }},
	{"resource", func(c *Concept) any { return c.Resource }, func(c *Concept) *yaml.Node { return strNode(c.Resource) }},
	{"tags", func(c *Concept) any { return c.Tags }, func(c *Concept) *yaml.Node { return strList(c.Tags) }},
	{"status", func(c *Concept) any { return c.Status }, func(c *Concept) *yaml.Node { return strNode(c.Status) }},
	{"superseded_by", func(c *Concept) any { return c.SupersededBy }, func(c *Concept) *yaml.Node { return strNode(c.SupersededBy) }},
	{"generated", func(c *Concept) any { return c.Generated }, func(c *Concept) *yaml.Node { return generatedNode(c.Generated) }},
	{"verified", func(c *Concept) any { return c.Verified }, func(c *Concept) *yaml.Node { return verifiedNode(c.Verified) }},
	{"stale_after", func(c *Concept) any { return c.StaleAfter }, func(c *Concept) *yaml.Node { return strNode(c.StaleAfter) }},
	{"runtime", func(c *Concept) any { return c.Runtime }, func(c *Concept) *yaml.Node { return strNode(c.Runtime) }},
	{"parameters", func(c *Concept) any { return c.Parameters }, func(c *Concept) *yaml.Node { return parametersNode(c.Parameters) }},
	{"computation", func(c *Concept) any { return c.Computation }, func(c *Concept) *yaml.Node { return strNode(c.Computation) }},
	{"executor", func(c *Concept) any { return c.Executor }, func(c *Concept) *yaml.Node { return executorNode(c.Executor) }},
	{"attester", func(c *Concept) any { return c.Attester }, func(c *Concept) *yaml.Node { return attesterNode(c.Attester) }},
	{"sources", func(c *Concept) any { return c.Sources }, func(c *Concept) *yaml.Node { return sourcesNode(c.Sources) }},
	{"usage_window", func(c *Concept) any { return c.UsageWindow }, func(c *Concept) *yaml.Node { return windowNode(c.UsageWindow) }},
	{"timestamp", func(c *Concept) any { return c.Timestamp }, func(c *Concept) *yaml.Node { return strNode(c.Timestamp) }},
}

// MarshalConcept renders a concept as an OKF Markdown file: the
// frontmatter block, then the body.
func MarshalConcept(c *Concept) ([]byte, error) {
	if strings.TrimSpace(c.Type) == "" {
		return nil, ErrNoType
	}
	var orig *Concept
	if c.fm != nil && c.fm.state == fmOK {
		orig, _ = decodeConcept(c.ID, c.fm)
	}
	var entries []fmEntry
	for _, k := range conceptKeys {
		e := fmEntry{key: k.name, node: k.enc(c)}
		if orig != nil {
			e.same = reflect.DeepEqual(normalize(k.get(orig)), normalize(k.get(c)))
		}
		entries = append(entries, e)
	}
	var origExt map[string]any
	if orig != nil {
		origExt = orig.Extensions
	}
	entries = append(entries, extensionEntries(origExt, c.Extensions, orig != nil)...)

	var fm *frontmatter
	if orig != nil {
		fm = c.fm
	}
	raw, same, err := renderFrontmatter(fm, entries)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	if same {
		b.WriteString(fm.head)
		b.WriteString(c.Body)
		return []byte(b.String()), nil
	}
	b.WriteString(delim + "\n")
	b.WriteString(raw)
	b.WriteString(delim + "\n")
	if orig == nil && !strings.HasPrefix(c.Body, "\n") {
		b.WriteString("\n")
	}
	b.WriteString(c.Body)
	if !strings.HasSuffix(c.Body, "\n") {
		b.WriteString("\n")
	}
	return []byte(b.String()), nil
}

// extensionEntries pairs the extension keys a file had with the current
// ones. A key the caller removed becomes an entry with no node.
func extensionEntries(orig, cur map[string]any, haveOrig bool) []fmEntry {
	keys := make(map[string]bool, len(orig)+len(cur))
	for k := range orig {
		keys[k] = true
	}
	for k := range cur {
		keys[k] = true
	}
	out := make([]fmEntry, 0, len(keys))
	for _, k := range sortedKeys(keys) {
		v, present := cur[k]
		e := fmEntry{key: k}
		if present {
			e.node = anyNode(v)
		}
		if haveOrig {
			ov, had := orig[k]
			e.same = had == present && reflect.DeepEqual(normalize(ov), normalize(v))
		}
		out = append(out, e)
	}
	return out
}

// normalize maps empty values to nil so an empty slice or map compares
// equal to an absent one.
func normalize(v any) any {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return nil
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Map:
		if rv.Len() == 0 {
			return nil
		}
	case reflect.Pointer:
		if rv.IsNil() {
			return nil
		}
	case reflect.String:
		if rv.Len() == 0 {
			return nil
		}
	}
	return v
}

// fmEntry is one frontmatter key to render. node nil means the key is
// absent; same means the value equals what the file already has.
type fmEntry struct {
	key  string
	node *yaml.Node
	same bool
}

// renderFrontmatter produces the text between the delimiter lines. With no
// original block it encodes the entries in order. With one, it returns the
// original text when nothing changed (same is true), and otherwise splices
// only the changed keys into it.
func renderFrontmatter(fm *frontmatter, entries []fmEntry) (string, bool, error) {
	if fm == nil {
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, e := range entries {
			if e.node != nil {
				m.Content = append(m.Content, keyNode(e.key), e.node)
			}
		}
		if len(m.Content) == 0 {
			return "", false, nil
		}
		s, err := encodeNode(m)
		return s, false, err
	}
	byKey := make(map[string]fmEntry, len(entries))
	changed := false
	for _, e := range entries {
		byKey[e.key] = e
		if !e.same {
			changed = true
		}
	}
	if !changed {
		return fm.raw, true, nil
	}
	if spliced, ok, err := splice(fm, entries, byKey); ok || err != nil {
		return spliced, false, err
	}
	// The block cannot be edited line by line (a flow mapping, or keys
	// sharing a line): rebuild it, keeping unchanged value nodes.
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	seen := make(map[string]bool)
	for i := 0; i+1 < len(fm.node.Content); i += 2 {
		k := fm.node.Content[i]
		seen[k.Value] = true
		e, known := byKey[k.Value]
		switch {
		case !known || e.same:
			m.Content = append(m.Content, k, fm.node.Content[i+1])
		case e.node != nil:
			m.Content = append(m.Content, k, e.node)
		}
	}
	for _, e := range entries {
		if !seen[e.key] && e.node != nil {
			m.Content = append(m.Content, keyNode(e.key), e.node)
		}
	}
	s, err := encodeNode(m)
	return s, false, err
}

// splice edits the original block line by line: each changed top-level key
// has its lines replaced, removed keys lose theirs, new keys are appended,
// and every other line (comments included) stays as written. ok is false
// when the block's layout does not allow it.
func splice(fm *frontmatter, entries []fmEntry, byKey map[string]fmEntry) (string, bool, error) {
	m := fm.node
	if m.Style&yaml.FlowStyle != 0 {
		return "", false, nil
	}
	lines := strings.SplitAfter(fm.raw, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	type span struct {
		key        string
		start, end int // 0-based line range [start, end)
	}
	var spans []span
	for i := 0; i+1 < len(m.Content); i += 2 {
		k := m.Content[i]
		if k.Line < 1 || k.Column != 1 {
			return "", false, nil
		}
		if n := len(spans); n > 0 && spans[n-1].start >= k.Line-1 {
			return "", false, nil
		}
		spans = append(spans, span{key: k.Value, start: k.Line - 1})
	}
	for i := range spans {
		end := len(lines)
		if i+1 < len(spans) {
			end = spans[i+1].start
		}
		// Trailing blank and comment lines belong to the gap, not the key.
		for end > spans[i].start+1 && isGapLine(lines[end-1]) {
			end--
		}
		spans[i].end = end
	}
	var b strings.Builder
	pos := 0
	if len(spans) > 0 {
		pos = spans[0].start
	}
	for _, l := range lines[:pos] {
		b.WriteString(l)
	}
	seen := make(map[string]bool, len(spans))
	for i, s := range spans {
		seen[s.key] = true
		e, known := byKey[s.key]
		switch {
		case !known || e.same:
			for _, l := range lines[s.start:s.end] {
				b.WriteString(l)
			}
		case e.node != nil:
			text, err := encodePair(s.key, e.node)
			if err != nil {
				return "", false, err
			}
			b.WriteString(text)
		}
		gapEnd := len(lines)
		if i+1 < len(spans) {
			gapEnd = spans[i+1].start
		}
		for _, l := range lines[s.end:gapEnd] {
			b.WriteString(l)
		}
	}
	for _, e := range entries {
		if seen[e.key] || e.node == nil {
			continue
		}
		text, err := encodePair(e.key, e.node)
		if err != nil {
			return "", false, err
		}
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteString("\n")
		}
		b.WriteString(text)
	}
	return b.String(), true, nil
}

func isGapLine(l string) bool {
	t := strings.TrimSpace(l)
	return t == "" || (strings.HasPrefix(l, "#"))
}

// encodePair encodes one `key: value` entry.
func encodePair(key string, v *yaml.Node) (string, error) {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{keyNode(key), v}}
	return encodeNode(m)
}

func encodeNode(n *yaml.Node) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return "", fmt.Errorf("okf: encode frontmatter: %w", err)
	}
	if err := enc.Close(); err != nil {
		return "", fmt.Errorf("okf: encode frontmatter: %w", err)
	}
	return buf.String(), nil
}

// --- node builders ----------------------------------------------------------

func keyNode(k string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}
}

// strNode encodes a string, quoted when a plain scalar would read as a
// number, boolean, timestamp or null (§4). Empty means absent.
func strNode(s string) *yaml.Node {
	if s == "" {
		return nil
	}
	return anyNode(s)
}

func anyNode(v any) *yaml.Node {
	n := &yaml.Node{}
	if err := n.Encode(v); err != nil {
		n = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: fmt.Sprint(v)}
	}
	return n
}

func strList(vs []string) *yaml.Node {
	if len(vs) == 0 {
		return nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, v := range vs {
		n.Content = append(n.Content, anyNode(v))
	}
	return n
}

// mapping builds a mapping from ordered pairs (nil values skipped) followed
// by extension keys, sorted.
func mapping(flow bool, pairs []pair, ext map[string]any) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if flow {
		m.Style = yaml.FlowStyle
	}
	for _, p := range pairs {
		if p.v != nil {
			m.Content = append(m.Content, keyNode(p.k), p.v)
		}
	}
	for _, k := range sortedKeys(ext) {
		m.Content = append(m.Content, keyNode(k), anyNode(ext[k]))
	}
	return m
}

// flowable reports whether a small mapping can be written in flow style
// ({ by, at }): its extension values, if any, are all scalars.
func flowable(ext map[string]any) bool {
	for _, v := range ext {
		switch v.(type) {
		case string, bool, int64, float64, nil:
		default:
			return false
		}
	}
	return true
}

type pair struct {
	k string
	v *yaml.Node
}

func generatedNode(g *Generated) *yaml.Node {
	if g == nil {
		return nil
	}
	return mapping(flowable(g.Extensions), []pair{{"by", strNode(g.By)}, {"at", strNode(g.At)}}, g.Extensions)
}

func verifiedNode(vs []Verification) *yaml.Node {
	if len(vs) == 0 {
		return nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, v := range vs {
		n.Content = append(n.Content, mapping(flowable(v.Extensions), []pair{{"by", strNode(v.By)}, {"at", strNode(v.At)}}, v.Extensions))
	}
	return n
}

func windowNode(w *Window) *yaml.Node {
	if w == nil {
		return nil
	}
	return mapping(flowable(w.Extensions), []pair{{"from", strNode(w.From)}, {"to", strNode(w.To)}}, w.Extensions)
}

func sourcesNode(ss []Source) *yaml.Node {
	if len(ss) == 0 {
		return nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, s := range ss {
		var count *yaml.Node
		if s.UsageCount != nil {
			count = anyNode(*s.UsageCount)
		}
		n.Content = append(n.Content, mapping(false, []pair{
			{"id", strNode(s.ID)},
			{"resource", strNode(s.Resource)},
			{"title", strNode(s.Title)},
			{"author", strNode(s.Author)},
			{"usage_count", count},
			{"last_modified", strNode(s.LastModified)},
			{"usage_window", windowNode(s.UsageWindow)},
		}, s.Extensions))
	}
	return n
}

func parametersNode(ps []Parameter) *yaml.Node {
	if len(ps) == 0 {
		return nil
	}
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, p := range ps {
		var req *yaml.Node
		if p.Required {
			req = anyNode(true)
		}
		n.Content = append(n.Content, mapping(flowable(p.Extensions), []pair{
			{"name", strNode(p.Name)}, {"type", strNode(p.Type)}, {"required", req},
		}, p.Extensions))
	}
	return n
}

func executorNode(e *Executor) *yaml.Node {
	if e == nil {
		return nil
	}
	return mapping(false, []pair{{"resource", strNode(e.Resource)}, {"receipt", strList(e.Receipt)}}, e.Extensions)
}

func attesterNode(a *Attester) *yaml.Node {
	if a == nil {
		return nil
	}
	return mapping(false, []pair{{"resource", strNode(a.Resource)}}, a.Extensions)
}

// scalarText renders a plain scalar extension value for metadata.
func scalarText(v any) string {
	switch t := v.(type) {
	case bool:
		return strconv.FormatBool(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

// --- whole bundles ----------------------------------------------------------

// WriteBundle writes the bundle under root: one file per concept (at its id
// plus ".md", creating directories as needed), and each index.md and log.md
// the bundle holds. Synthesized indexes are not written. Assets and
// non-concept Markdown files are not part of a Bundle's content, so
// writing over the directory the bundle was read from leaves them as they
// are.
func WriteBundle(root string, b *Bundle) error {
	for _, c := range b.conceptsToWrite() {
		data, err := MarshalConcept(c)
		if err != nil {
			return fmt.Errorf("%s: %w", c.ID, err)
		}
		if err := writeFile(root, c.ID+".md", data); err != nil {
			return err
		}
	}
	for _, dir := range sortedKeys(b.Indexes) {
		data, err := marshalIndex(b.Indexes[dir])
		if err != nil {
			return fmt.Errorf("%s: %w", path.Join(dir, "index.md"), err)
		}
		if err := writeFile(root, path.Join(dir, "index.md"), data); err != nil {
			return err
		}
	}
	for _, dir := range sortedKeys(b.Logs) {
		if err := writeFile(root, path.Join(dir, "log.md"), marshalLog(b.Logs[dir])); err != nil {
			return err
		}
	}
	return nil
}

// writeFile writes data to root/rel (rel uses forward slashes), creating
// parent directories. World-readable permissions are correct here: an OKF
// bundle is shareable knowledge meant to be committed to git and
// distributed (§3), not a secret.
func writeFile(root, rel string, data []byte) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { // #nosec G301 -- bundle dirs must be traversable; OKF bundles are git-distributed knowledge, not secrets
		return err
	}
	return os.WriteFile(p, data, 0o644) // #nosec G306 -- 0644 is correct; OKF concepts are git-committed shareable markdown, not secrets
}

// marshalIndex renders an index.md. Only the bundle root carries
// frontmatter (§8). An existing root block is kept as written, with only
// changed metadata keys rewritten, as §8.1 requires of regenerators.
func marshalIndex(idx Index) ([]byte, error) {
	var b strings.Builder
	if idx.Dir == "" && (idx.fm.state == fmInvalid || idx.fm.state == fmDuplicate) && idx.fm.head != "" {
		// A block this package cannot read is still the bundle's to keep.
		b.WriteString(idx.fm.head)
		b.WriteString("\n")
	} else if idx.Dir == "" {
		raw, same, err := indexFrontmatter(idx)
		if err != nil {
			return nil, err
		}
		switch {
		case same:
			b.WriteString(idx.fm.head)
			b.WriteString("\n")
		case raw != "":
			b.WriteString(delim + "\n" + raw + delim + "\n\n")
		}
	}
	b.WriteString(strings.TrimRight(idx.Body, "\n"))
	b.WriteString("\n")
	return []byte(b.String()), nil
}

func indexFrontmatter(idx Index) (string, bool, error) {
	title := idx.Title
	var fm *frontmatter
	var orig Index
	if idx.fm.state == fmOK {
		fm = &idx.fm
		orig = parseIndex("", idx.fm.head)
	}
	if title == dirTitle(idx.Dir) && (fm == nil || orig.Title == dirTitle(idx.Dir)) {
		// The derived display title, not one the file declared.
		title = ""
		orig.Title = ""
	}
	entries := make([]fmEntry, 0, 4+len(orig.Extensions)+len(idx.Extensions))
	entries = append(entries,
		fmEntry{key: okfVersionKey, node: strNode(idx.Version), same: fm != nil && orig.Version == idx.Version},
		fmEntry{key: "title", node: strNode(title), same: fm != nil && orig.Title == title},
		fmEntry{key: "description", node: strNode(idx.Description), same: fm != nil && orig.Description == idx.Description},
		fmEntry{key: "license", node: strNode(idx.License), same: fm != nil && orig.License == idx.License},
	)
	entries = append(entries, extensionEntries(orig.Extensions, idx.Extensions, fm != nil)...)
	return renderFrontmatter(fm, entries)
}

// marshalLog renders a log.md in §9's form: `## YYYY-MM-DD` headings in
// entry order (newest first by convention), each followed by its
// `* **Kind**: text` items. Entries without a date come first; an entry
// with a full date-time is grouped under its date.
func marshalLog(lg Log) []byte {
	var b strings.Builder
	b.WriteString("# Update Log\n")
	currentDate := ""
	for _, e := range lg.Entries {
		d := dateOf(e.Timestamp)
		if d != currentDate && d != "" {
			b.WriteString("\n## ")
			b.WriteString(d)
			b.WriteString("\n")
			currentDate = d
		}
		b.WriteString("* ")
		if e.Kind != "" {
			b.WriteString("**")
			b.WriteString(e.Kind)
			b.WriteString("**: ")
		}
		b.WriteString(e.Text)
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// dateOf reduces a timestamp to its YYYY-MM-DD date, or "".
func dateOf(ts string) string {
	if len(ts) >= 10 && dateRe.MatchString(ts[:10]) {
		return ts[:10]
	}
	return ""
}

// sortedKeys returns a map's keys sorted, for deterministic output.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// itoa converts a small non-negative int to its decimal string.
func itoa(n int) string { return strconv.Itoa(n) }
