package skill_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/skill"
)

// parseFront parses a SKILL.md made of the given frontmatter lines and a
// short body.
func parseFront(t *testing.T, front string) (*skill.Skill, error) {
	t.Helper()
	return skill.Parse([]byte("---\n"+front+"\n---\nbody"), "")
}

// TestParse_ScalarForms checks scalar values through Extra, which keeps
// the value exactly as parsed (Parse trims the spec fields).
func TestParse_ScalarForms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, value, want string
	}{
		{"literal keep chomping", "|+\n  x\n", "x\n\n"},
		{"literal clip chomping", "|\n  x\n", "x\n"},
		{"explicit indentation indicator", "|2\n    indented\n  base\n", "  indented\nbase\n"},
		{"folded keeps more-indented lines", ">\n  a\n    b\n  c\n", "a\n  b\nc\n"},
		{"block header comment", "| # note\n  x\n", "x\n"},
		{"empty block", "|", ""},
		{"double-quoted escapes", `"a\tb\rc\x41\u00e9\U0001F600\/\\\"\ d"`, "a\tb\rcAé😀/\\\" d"},
		{"double-quoted NUL escape", `"a\0b"`, "a\x00b"},
		{"double-quoted blank line folds to newline", "\"one\n\n  two\"", "one\ntwo"},
		{"quoted value with trailing comment", `"v" # note`, "v"},
		// YAML 1.2 spec 7.3.1: a backslash at the end of a line escapes the
		// line break, so the lines join with nothing between them.
		{"double-quoted escaped line break", "\"abc\\\n  def\"", "abcdef"},
		{"escaped line break keeps white space before it", "\"abc \\\n  def\"", "abc def"},
		{"escaped backslash before a line break", "\"abc\\\\\n  def\"", "abc\\ def"},
		{"empty line after an escaped line break", "\"abc\\\n\n  def\"", "abc\ndef"},
		{"escaped space at the end of a line", "\"sp\\ \n  next\"", "sp  next"},
		{"escaped tab at the end of a line", "\"c\\\t\n d\"", "c\t d"},
		// Flow folding drops white space before a line break.
		{"double-quoted trailing white space folds", "\"abc   \n  def\"", "abc def"},
		{"single-quoted trailing white space folds", "'abc   \n  def'", "abc def"},
		{"two blank lines fold to two newlines", "\"abc\n\n\n  def\"", "abc\n\ndef"},
		{"trailing white space on the last line is kept", "'it''s\n\n  ok  '", "it's\nok  "},
		{"single-quoted escapes only quotes", `'a\n''b'`, `a\n'b`},
		{"empty value", "", ""},
		{"comment-only value", "# nothing here", ""},
		{"number kept as written", "007", "007"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, err := parseFront(t, "description: d\nx-value: "+c.value+"\nlicense: MIT")
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Extra["x-value"]; got != c.want {
				t.Fatalf("x-value = %q, want %q", got, c.want)
			}
			if s.License != "MIT" {
				t.Fatalf("the key after the value was not parsed: license = %q", s.License)
			}
		})
	}
}

func TestParse_FlowAndBlockCollections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		front    string
		tools    []string
		metadata map[string]string
		extra    map[string]string
	}{
		{
			name:  "flow sequence of tools",
			front: `allowed-tools: [Read, "Bash(git:*)", 'Write']`,
			tools: []string{"Read", "Bash(git:*)", "Write"},
		},
		{
			name:  "empty flow sequence",
			front: "allowed-tools: []",
		},
		{
			name:  "block sequence drops blank items",
			front: "allowed-tools:\n  - Read\n  - ''\n  - Grep",
			tools: []string{"Read", "Grep"},
		},
		{
			name:     "empty flow mapping",
			front:    "metadata: {}",
			metadata: map[string]string{},
		},
		{
			name:     "flow mapping with empty and quoted values",
			front:    `metadata: {owner: , tier: "gold"}`,
			metadata: map[string]string{"owner": "", "tier": "gold"},
		},
		{
			name:  "empty metadata",
			front: "metadata:",
		},
		{
			name:  "unknown sequence field joined with spaces",
			front: "x-tags:\n  - a\n  - b",
			extra: map[string]string{"x-tags": "a b"},
		},
		{
			name:  "unknown mapping field in document order",
			front: "x-owner:\n  team: core\n  lead: ana",
			extra: map[string]string{"x-owner": "team: core, lead: ana"},
		},
		{
			name:  "quoted keys",
			front: "\"x-quoted\": v\n'x-single':\tw",
			extra: map[string]string{"x-quoted": "v", "x-single": "w"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, err := parseFront(t, "description: d\n"+c.front)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(s.AllowedTools, c.tools) {
				t.Errorf("AllowedTools = %#v, want %#v", s.AllowedTools, c.tools)
			}
			if !reflect.DeepEqual(s.Metadata, c.metadata) {
				t.Errorf("Metadata = %#v, want %#v", s.Metadata, c.metadata)
			}
			if !reflect.DeepEqual(s.Extra, c.extra) {
				t.Errorf("Extra = %#v, want %#v", s.Extra, c.extra)
			}
		})
	}
}

func TestParse_QuotedNameKey(t *testing.T) {
	t.Parallel()
	s, err := parseFront(t, "'name': quoted\ndescription: d")
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "quoted" {
		t.Fatalf("Name = %q, want quoted", s.Name)
	}
}

func TestParse_FrontmatterErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, doc, want string
	}{
		{"invalid UTF-8", "---\nname: \xff\ndescription: d\n---\n", "SKILL.md is not valid UTF-8"},
		{"indented top-level key", "---\nname: \"n\"\n  description: d\n---\n", "(line 3): unexpected indentation"},
		{"sequence item expected", "---\ndescription: d\nallowed-tools:\n  - a\n  b: c\n---\n", "expected a sequence item"},
		{"error inside sequence item", "---\ndescription: d\nallowed-tools:\n  - \"open\n---\n", "unterminated quoted value"},
		{"nested sequence", "---\ndescription: d\nallowed-tools:\n  - [a, b]\n---\n", "nested collections are not supported"},
		{"sequence over-indented", "---\ndescription: d\nallowed-tools:\n  - \"a\"\n    b\n---\n", "unexpected indentation"},
		{"mapping entry expected", "---\ndescription: d\nmetadata:\n  a: b\n  just text\n---\n", "expected \"key: value\""},
		{"duplicate nested key", "---\ndescription: d\nmetadata:\n  a: b\n  a: c\n---\n", "duplicate key \"a\""},
		{"error inside mapping value", "---\ndescription: d\nmetadata:\n  a: 'open\n---\n", "unterminated quoted value"},
		{"mapping over-indented", "---\ndescription: d\nmetadata:\n  a: \"b\"\n    c: d\n---\n", "unexpected indentation"},
		{"invalid block header", "---\ndescription: |x\n  text\n---\n", "invalid block scalar header \"|x\""},
		{"block line under-indented", "---\ndescription: |\n    a\n  b\n---\n", "less indented than its first line"},
		{"text after quoted value", "---\nname: \"n\" extra\ndescription: d\n---\n", "unexpected text after quoted value"},
		{"quoted value runs into next key", "---\ndescription: \"open\nlicense: MIT\n---\n", "unterminated quoted value"},
		{"flow mapping not closed", "---\ndescription: d\nmetadata: {a: b\n---\n", "flow mappings must close on the same line"},
		{"flow mapping item without colon", "---\ndescription: d\nmetadata: {a}\n---\n", "expected \"key: value\" in flow mapping"},
		{"flow mapping nested value", "---\ndescription: d\nmetadata: {a: [x]}\n---\n", "unsupported flow value [x]"},
		{"flow mapping duplicate key", "---\ndescription: d\nmetadata: {a: 1, a: 2}\n---\n", "duplicate key \"a\""},
		{"flow mapping bad escape", "---\ndescription: d\nmetadata: {a: \"\\q\"}\n---\n", "unknown escape \\q in quoted value"},
		{"flow sequence not closed", "---\ndescription: d\nallowed-tools: [a, b\n---\n", "flow sequences must close on the same line"},
		{"flow sequence malformed quote", "---\ndescription: d\nallowed-tools: [\"a]\n---\n", "malformed quoted value \"a"},
		{"flow sequence text after quote", "---\ndescription: d\nallowed-tools: [\"a\"b]\n---\n", "malformed quoted value \"a\"b"},
		{"unterminated quoted key", "---\n\"name: n\ndescription: d\n---\n", "expected \"key: value\""},
		{"quoted key without colon", "---\n\"name\" n\ndescription: d\n---\n", "expected \"key: value\""},
		{"quoted key colon without space", "---\n\"name\":n\ndescription: d\n---\n", "expected \"key: value\""},
		{"quoted key with bad escape", "---\n\"na\\qme\": n\ndescription: d\n---\n", "expected \"key: value\""},
		{"empty key", "---\n: v\ndescription: d\n---\n", "expected \"key: value\""},
		{"top-level sequence", "---\n- a: b\ndescription: d\n---\n", "expected \"key: value\""},
		{"short hex escape", "---\ndescription: \"\\x4\"\n---\n", "short escape in quoted value"},
		{"invalid hex escape", "---\ndescription: \"\\xZZ\"\n---\n", "invalid escape in quoted value"},
		{"surrogate escape", "---\ndescription: \"\\uD800\"\n---\n", "invalid escape in quoted value"},
		{"unknown escape", "---\ndescription: \"\\q\"\n---\n", "unknown escape \\q in quoted value"},
		{"tag", "---\ndescription: !str d\n---\n", "anchors, aliases and tags are not supported"},
		{"metadata scalar", "---\ndescription: d\nmetadata: text\n---\n", "field \"metadata\" must be a mapping of strings"},
		{"metadata sequence", "---\ndescription: d\nmetadata: [a]\n---\n", "field \"metadata\" must be a mapping of strings"},
		{"allowed-tools mapping", "---\ndescription: d\nallowed-tools: {a: b}\n---\n", "field \"allowed-tools\" must be a string"},
		{"name sequence", "---\nname:\n  - a\ndescription: d\n---\n", "field \"name\" must be a string"},
		{"license mapping", "---\ndescription: d\nlicense: {a: b}\n---\n", "field \"license\" must be a string"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, err := skill.Parse([]byte(c.doc), "")
			if err == nil {
				t.Fatalf("Parse = %+v, want an error containing %q", s, c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %q, want it to contain %q", err, c.want)
			}
		})
	}
}

// TestParse_FrontmatterErrorLines checks that an error names the line of
// the file it is on, counting the opening "---" as line 1.
func TestParse_FrontmatterErrorLines(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, doc string
		line      int
	}{
		{"tag on the key line", "---\ndescription: !str d\n---\n", 2},
		{"unclosed flow mapping", "---\ndescription: d\nmetadata: {a: b\n---\n", 3},
		{"unclosed flow sequence", "---\ndescription: d\nallowed-tools: [a, b\n---\n", 3},
		{"flow mapping duplicate key", "---\ndescription: d\nmetadata: {a: 1, a: 2}\n---\n", 3},
		{"invalid block header", "---\ndescription: |x\n  text\n---\n", 2},
		{"block line under-indented", "---\ndescription: |\n    a\n  b\n---\n", 4},
		{"text after quoted value", "---\nname: \"n\" extra\ndescription: d\n---\n", 2},
		{"text after a multi-line quoted value", "---\nname: \"n\n  m\" extra\ndescription: d\n---\n", 3},
		{"unknown escape", "---\ndescription: \"\\q\"\n---\n", 2},
		{"unterminated quoted value", "---\ndescription: \"open\nlicense: MIT\n---\n", 2},
		{"unterminated quoted mapping value", "---\ndescription: d\nmetadata:\n  a: 'open\n---\n", 4},
		{"unexpected top-level indentation", "---\nname: \"n\"\n  description: d\n---\n", 3},
		{"sequence item expected", "---\ndescription: d\nallowed-tools:\n  - a\n  b: c\n---\n", 5},
		{"nested sequence item", "---\ndescription: d\nallowed-tools:\n  - [a, b]\n---\n", 4},
		{"nested mapping value", "---\ndescription: d\nmetadata:\n  a: [x]\n---\n", 4},
		{"duplicate nested key", "---\ndescription: d\nmetadata:\n  a: b\n  a: c\n---\n", 5},
		{"after blank and comment lines", "---\n\n# c\ndescription: !str d\n---\n", 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := skill.Parse([]byte(c.doc), "")
			if err == nil {
				t.Fatal("Parse succeeded, want an error")
			}
			want := fmt.Sprintf("(line %d):", c.line)
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %q, want it to contain %q", err, want)
			}
		})
	}
}

func TestParse_BOMAndClosingDots(t *testing.T) {
	t.Parallel()
	doc := "\xef\xbb\xbf---\nname: n\ndescription: d\n...\n\n\nThe body."
	s, err := skill.Parse([]byte(doc), "/skills/n")
	if err != nil {
		t.Fatal(err)
	}
	if s.Body != "The body." {
		t.Errorf("Body = %q, want leading blank lines dropped", s.Body)
	}
	if s.Dir != "/skills/n" {
		t.Errorf("Dir = %q, want the dir passed to Parse", s.Dir)
	}
}
