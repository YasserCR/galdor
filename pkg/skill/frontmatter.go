package skill

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// value is one parsed frontmatter value: a scalar, a mapping of scalars
// or a sequence of scalars. Exactly one of the three is meaningful,
// named by kind.
type value struct {
	kind   valueKind
	scalar string
	m      map[string]string
	keys   []string // m's keys in document order
	seq    []string
}

type valueKind int

const (
	kindScalar valueKind = iota
	kindMap
	kindSeq
)

// errNoFrontmatter reports a SKILL.md that does not open with "---".
var errNoFrontmatter = errors.New("SKILL.md must start with YAML frontmatter (---)")

// splitFrontmatter separates the YAML frontmatter from the Markdown body.
// The document must open with a "---" line; the frontmatter ends at the
// next "---" (or "...") line.
func splitFrontmatter(doc []byte) (front []string, body string, err error) {
	doc = bytes.TrimPrefix(doc, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(doc) {
		return nil, "", errors.New("SKILL.md is not valid UTF-8")
	}
	text := strings.ReplaceAll(string(doc), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], " \t") != "---" {
		return nil, "", errNoFrontmatter
	}
	for i := 1; i < len(lines); i++ {
		l := strings.TrimRight(lines[i], " \t")
		if l == "---" || l == "..." {
			body = strings.Join(lines[i+1:], "\n")
			return lines[1:i], strings.TrimLeft(body, "\n"), nil
		}
	}
	return nil, "", errors.New("SKILL.md frontmatter is not closed with ---")
}

// parseFrontmatter reads the YAML subset skill frontmatter uses: a
// top-level mapping whose values are scalars (plain, quoted or block),
// mappings of scalars, or sequences of scalars. Anchors, aliases, tags
// and nested collections are not supported.
//
// It is lenient where real skills commonly bend YAML: a plain scalar may
// contain ": " (as in "description: Use when: ..."), and numbers and
// booleans are kept as the text written.
func parseFrontmatter(lines []string) (map[string]value, []string, error) {
	p := &parser{lines: lines}
	out := map[string]value{}
	var order []string
	for p.skipBlank(); p.i < len(p.lines); p.skipBlank() {
		line := p.lines[p.i]
		if indentOf(line) != 0 {
			return nil, nil, p.errf("unexpected indentation")
		}
		key, rest, ok := splitKey(line)
		if !ok {
			return nil, nil, p.errf("expected \"key: value\"")
		}
		if _, dup := out[key]; dup {
			return nil, nil, p.errf("duplicate key %q", key)
		}
		p.i++
		v, err := p.value(rest, 0)
		if err != nil {
			return nil, nil, err
		}
		out[key] = v
		order = append(order, key)
	}
	return out, order, nil
}

type parser struct {
	lines []string
	i     int
}

// errf reports a problem on the line the parser is looking at.
func (p *parser) errf(format string, args ...any) error {
	return p.errAt(p.i, format, args...)
}

// errAt reports a problem on lines[i]. lines[0] is the document's
// second line, the first one after the opening "---".
func (p *parser) errAt(i int, format string, args ...any) error {
	return fmt.Errorf("invalid YAML in frontmatter (line %d): %s", i+2, fmt.Sprintf(format, args...))
}

// skipBlank advances past empty and comment-only lines.
func (p *parser) skipBlank() {
	for p.i < len(p.lines) {
		t := strings.TrimSpace(p.lines[p.i])
		if t != "" && !strings.HasPrefix(t, "#") {
			return
		}
		p.i++
	}
}

// value parses the value that follows "key:" or "-" on the line just
// consumed (rest) and any continuation lines indented deeper than parent.
func (p *parser) value(rest string, parent int) (value, error) {
	at := p.i - 1 // the line rest came from
	// Keep trailing white space: in a quoted value, "\ " or "\<tab>" at
	// the end of the line is an escape, not an escaped line break.
	rest = strings.TrimLeft(rest, " \t")
	switch {
	case strings.TrimSpace(rest) == "" || strings.HasPrefix(rest, "#"):
		return p.nested(parent)
	case rest[0] == '|' || rest[0] == '>':
		s, err := p.block(rest, parent, at)
		return value{scalar: s}, err
	case rest[0] == '"' || rest[0] == '\'':
		s, err := p.quoted(rest, parent, at)
		return value{scalar: s}, err
	case rest[0] == '[':
		seq, err := flowSeq(rest)
		if err != nil {
			return value{}, p.errAt(at, "%v", err)
		}
		return value{kind: kindSeq, seq: seq}, nil
	case rest[0] == '{':
		return p.flowMap(rest, at)
	case rest[0] == '&' || rest[0] == '*' || rest[0] == '!':
		return value{}, p.errAt(at, "anchors, aliases and tags are not supported")
	}
	return value{scalar: p.plain(rest, parent)}, nil
}

// nested parses an indented mapping or sequence below a "key:" line.
// With nothing indented below, the value is an empty scalar.
func (p *parser) nested(parent int) (value, error) {
	p.skipBlank()
	if p.i >= len(p.lines) || indentOf(p.lines[p.i]) <= parent {
		return value{}, nil
	}
	ind := indentOf(p.lines[p.i])
	first := strings.TrimSpace(p.lines[p.i])
	if first == "-" || strings.HasPrefix(first, "- ") {
		var seq []string
		for p.skipBlank(); p.i < len(p.lines) && indentOf(p.lines[p.i]) == ind; p.skipBlank() {
			t := strings.TrimSpace(p.lines[p.i])
			if t != "-" && !strings.HasPrefix(t, "- ") {
				return value{}, p.errf("expected a sequence item")
			}
			item := p.i
			p.i++
			v, err := p.value(strings.TrimPrefix(t, "-"), ind)
			if err != nil {
				return value{}, err
			}
			if v.kind != kindScalar {
				return value{}, p.errAt(item, "nested collections are not supported")
			}
			seq = append(seq, v.scalar)
		}
		if p.i < len(p.lines) && indentOf(p.lines[p.i]) > parent {
			return value{}, p.errf("unexpected indentation")
		}
		return value{kind: kindSeq, seq: seq}, nil
	}
	v := value{kind: kindMap, m: map[string]string{}}
	for p.skipBlank(); p.i < len(p.lines) && indentOf(p.lines[p.i]) == ind; p.skipBlank() {
		key, rest, ok := splitKey(strings.TrimSpace(p.lines[p.i]))
		if !ok {
			return value{}, p.errf("expected \"key: value\"")
		}
		if _, dup := v.m[key]; dup {
			return value{}, p.errf("duplicate key %q", key)
		}
		entry := p.i
		p.i++
		sub, err := p.value(rest, ind)
		if err != nil {
			return value{}, err
		}
		if sub.kind != kindScalar {
			return value{}, p.errAt(entry, "nested collections are not supported")
		}
		v.m[key] = sub.scalar
		v.keys = append(v.keys, key)
	}
	if p.i < len(p.lines) && indentOf(p.lines[p.i]) > parent {
		return value{}, p.errf("unexpected indentation")
	}
	return v, nil
}

// plain reads a plain scalar and folds any deeper-indented continuation
// lines into it with single spaces.
func (p *parser) plain(first string, parent int) string {
	parts := []string{stripComment(first)}
	for p.i < len(p.lines) {
		l := p.lines[p.i]
		t := strings.TrimSpace(l)
		if t == "" || indentOf(l) <= parent {
			break
		}
		parts = append(parts, stripComment(t))
		p.i++
	}
	return strings.Join(parts, " ")
}

// block reads a literal (|) or folded (>) block scalar whose header is
// on lines[at].
func (p *parser) block(header string, parent, at int) (string, error) {
	h := stripComment(header)
	folded := h[0] == '>'
	chomp := byte(0)
	explicit := 0
	for _, c := range h[1:] {
		switch {
		case c == '-' || c == '+':
			chomp = byte(c)
		case c >= '1' && c <= '9':
			explicit = int(c - '0')
		default:
			return "", p.errAt(at, "invalid block scalar header %q", h)
		}
	}
	var raw []string
	ind := 0
	if explicit > 0 {
		ind = parent + explicit
	}
	for p.i < len(p.lines) {
		l := p.lines[p.i]
		if strings.TrimSpace(l) == "" {
			raw = append(raw, "")
			p.i++
			continue
		}
		li := indentOf(l)
		if li <= parent {
			break
		}
		if ind == 0 {
			ind = li
		}
		if li < ind {
			return "", p.errf("block scalar line is less indented than its first line")
		}
		raw = append(raw, l[ind:])
		p.i++
	}
	// Trailing blank lines belong to the chomping indicator, not the content.
	trailing := 0
	for len(raw) > 0 && raw[len(raw)-1] == "" {
		raw = raw[:len(raw)-1]
		trailing++
	}
	var b strings.Builder
	for i, l := range raw {
		if i > 0 {
			prev := raw[i-1]
			switch {
			case !folded || l == "":
				// Literal blocks keep every line break; in folded blocks
				// each empty line stands for one line break.
				b.WriteByte('\n')
			case prev == "":
				// The empty lines before this one already wrote the breaks.
			case strings.HasPrefix(l, " ") || strings.HasPrefix(prev, " "):
				// More-indented lines are not folded.
				b.WriteByte('\n')
			default:
				b.WriteByte(' ')
			}
		}
		b.WriteString(l)
	}
	s := b.String()
	switch {
	case len(raw) == 0:
		return "", nil
	case chomp == '-':
	case chomp == '+':
		s += "\n" + strings.Repeat("\n", trailing)
	default:
		s += "\n"
	}
	return s, nil
}

// quoted reads a single- or double-quoted scalar that opens on
// lines[at] and may continue over several lines. Errors in the value
// itself are reported on the line it opens on.
func (p *parser) quoted(first string, parent, at int) (string, error) {
	q := first[0]
	text := first[1:]
	for {
		if end, ok := closingQuote(text, q); ok {
			if tail := strings.TrimSpace(text[end+1:]); tail != "" && !strings.HasPrefix(tail, "#") {
				// The closing quote is on the last line consumed.
				return "", p.errAt(p.i-1, "unexpected text after quoted value")
			}
			s, err := unquote(text[:end], q)
			if err != nil {
				return "", p.errAt(at, "%v", err)
			}
			return s, nil
		}
		if p.i >= len(p.lines) {
			return "", p.errAt(at, "unterminated quoted value")
		}
		l := p.lines[p.i]
		if strings.TrimSpace(l) != "" && indentOf(l) <= parent {
			return "", p.errAt(at, "unterminated quoted value")
		}
		p.i++
		// Leading white space of a continuation line is not content.
		// Trailing white space is left for unquote, which decides by
		// whether the line break after it is escaped.
		text += "\n" + strings.TrimLeft(l, " \t")
	}
}

// flowMap reads a {k: v, ...} mapping written on lines[at].
func (p *parser) flowMap(rest string, at int) (value, error) {
	body := stripComment(rest)
	if !strings.HasSuffix(body, "}") {
		return value{}, p.errAt(at, "flow mappings must close on the same line")
	}
	v := value{kind: kindMap, m: map[string]string{}}
	inner := strings.TrimSpace(body[1 : len(body)-1])
	if inner == "" {
		return v, nil
	}
	for _, item := range strings.Split(inner, ",") {
		k, val, ok := splitKey(strings.TrimSpace(item))
		if !ok {
			return value{}, p.errAt(at, "expected \"key: value\" in flow mapping")
		}
		s, err := flowScalar(strings.TrimSpace(val))
		if err != nil {
			return value{}, p.errAt(at, "%v", err)
		}
		if _, dup := v.m[k]; dup {
			return value{}, p.errAt(at, "duplicate key %q", k)
		}
		v.m[k] = s
		v.keys = append(v.keys, k)
	}
	return v, nil
}

func flowSeq(rest string) ([]string, error) {
	body := stripComment(rest)
	if !strings.HasSuffix(body, "]") {
		return nil, errors.New("flow sequences must close on the same line")
	}
	inner := strings.TrimSpace(body[1 : len(body)-1])
	if inner == "" {
		return nil, nil
	}
	var out []string
	for _, item := range strings.Split(inner, ",") {
		s, err := flowScalar(strings.TrimSpace(item))
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func flowScalar(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if s[0] == '"' || s[0] == '\'' {
		end, ok := closingQuote(s[1:], s[0])
		if !ok || end != len(s)-2 {
			return "", fmt.Errorf("malformed quoted value %s", s)
		}
		return unquote(s[1:end+1], s[0])
	}
	if strings.ContainsAny(s[:1], "[{&*!") {
		return "", fmt.Errorf("unsupported flow value %s", s)
	}
	return s, nil
}

// splitKey splits "key: rest" at the first colon followed by a space or
// the end of the line. Keys may be quoted.
func splitKey(line string) (key, rest string, ok bool) {
	if line != "" && (line[0] == '"' || line[0] == '\'') {
		end, found := closingQuote(line[1:], line[0])
		if !found {
			return "", "", false
		}
		k, err := unquote(line[1:end+1], line[0])
		after := line[end+2:]
		if err != nil || !strings.HasPrefix(after, ":") {
			return "", "", false
		}
		if len(after) > 1 && after[1] != ' ' && after[1] != '\t' {
			return "", "", false
		}
		return k, after[1:], true
	}
	for i := 0; i < len(line); i++ {
		if line[i] != ':' {
			continue
		}
		if i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t' {
			key = strings.TrimSpace(line[:i])
			if key == "" || strings.HasPrefix(key, "- ") || strings.HasPrefix(key, "#") {
				return "", "", false
			}
			return key, line[i+1:], true
		}
	}
	return "", "", false
}

// closingQuote returns the index in s of the quote that closes a value
// opened with q.
func closingQuote(s string, q byte) (int, bool) {
	for i := 0; i < len(s); i++ {
		switch {
		case q == '"' && s[i] == '\\':
			i++
		case s[i] == q && q == '\'' && i+1 < len(s) && s[i+1] == '\'':
			i++
		case s[i] == q:
			return i, true
		}
	}
	return 0, false
}

// unquote decodes the inside of a quoted scalar, whose lines are
// joined with "\n" and have no leading white space. It follows YAML 1.2
// flow folding (spec 7.3): white space before a line break is dropped,
// a line break folds to a space, and each empty line stands for one
// line break. In double quotes, a backslash at the end of a line escapes
// the break: the lines join with nothing between them, and the white
// space before the backslash is kept.
func unquote(s string, q byte) (string, error) {
	var b strings.Builder
	ws := 0 // white space read but not yet written: dropped at a line break
	flushWS := func(i int) {
		b.WriteString(s[i-ws : i])
		ws = 0
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t':
			ws++
		case c == '\n':
			ws = 0
			empty := 0
			for i+1 < len(s) && s[i+1] == '\n' {
				empty++
				i++
			}
			if empty == 0 {
				b.WriteByte(' ')
			} else {
				b.WriteString(strings.Repeat("\n", empty))
			}
		case q == '\'' && c == '\'':
			// Only "''" can appear inside single quotes; it stands for one quote.
			flushWS(i)
			b.WriteByte('\'')
			i++
		case q == '"' && c == '\\':
			flushWS(i)
			i++
			if i >= len(s) {
				return "", errors.New("trailing backslash in quoted value")
			}
			switch s[i] {
			case '\n':
				// Escaped line break; empty lines after it still count.
				for i+1 < len(s) && s[i+1] == '\n' {
					b.WriteByte('\n')
					i++
				}
			case 'n':
				b.WriteByte('\n')
			case 't', '\t':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '0':
				b.WriteByte(0)
			case '"', '\\', '/', ' ':
				b.WriteByte(s[i])
			case 'x', 'u', 'U':
				n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[s[i]]
				if i+n >= len(s) {
					return "", errors.New("short escape in quoted value")
				}
				r, err := strconv.ParseInt(s[i+1:i+1+n], 16, 32)
				if err != nil || !utf8.ValidRune(rune(r)) {
					return "", errors.New("invalid escape in quoted value")
				}
				b.WriteRune(rune(r))
				i += n
			default:
				return "", fmt.Errorf("unknown escape \\%c in quoted value", s[i])
			}
		default:
			flushWS(i)
			b.WriteByte(c)
		}
	}
	flushWS(len(s))
	return b.String(), nil
}

// stripComment drops a trailing " #comment" from a plain value.
func stripComment(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

func indentOf(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}
