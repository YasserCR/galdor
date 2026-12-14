package okf

import (
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// Frontmatter handling (§4). A frontmatter block starts with a first line
// that is exactly `---` and ends at the next line that is exactly `---`.
// The text between them must parse as a YAML 1.2 mapping. The block is kept
// as a yaml.Node so a producer can write back the values it did not change
// exactly as they were (§4: no re-serialization of unchanged values), and so
// keys this package does not know survive a round trip (§4.1).

const delim = "---"

// bom is the UTF-8 byte order mark, tolerated at the start of a file.
const bom = "\ufeff"

// fmState classifies a file's frontmatter block.
type fmState int

const (
	// fmAbsent: the file does not start with a `---` line.
	fmAbsent fmState = iota
	// fmOK: the block parsed as a YAML mapping without duplicate keys.
	fmOK
	// fmInvalid: the block is unterminated, is not YAML, or is not a mapping.
	fmInvalid
	// fmDuplicate: the block repeats a key.
	fmDuplicate
)

// frontmatter is one parsed frontmatter block.
type frontmatter struct {
	state fmState
	// raw is the text between the delimiter lines, verbatim.
	raw string
	// head is the file up to where body starts: both delimiter lines and
	// raw, verbatim.
	head string
	// node is the top-level mapping (nil unless state is fmOK).
	node *yaml.Node
	// body is everything after the closing delimiter line, verbatim.
	body string
	// bodyLine is the 1-based line number where body starts.
	bodyLine int
	// problem describes an fmInvalid block; dupKey/dupLine an fmDuplicate.
	problem string
	dupKey  string
	dupLine int
}

// startsWithFrontmatter reports whether text opens a frontmatter block.
func startsWithFrontmatter(text string) bool {
	text = strings.TrimPrefix(text, bom)
	first, _, _ := strings.Cut(text, "\n")
	return strings.TrimSuffix(first, "\r") == delim
}

// parseFrontmatter splits a Markdown file into its frontmatter block and its
// body, and parses the block.
func parseFrontmatter(text string) frontmatter {
	text = strings.TrimPrefix(text, bom)
	if !startsWithFrontmatter(text) {
		return frontmatter{state: fmAbsent, body: text, bodyLine: 1}
	}
	nl := strings.IndexByte(text, '\n')
	if nl < 0 {
		return frontmatter{state: fmInvalid, problem: "the closing --- line is missing", bodyLine: 2}
	}
	start := nl + 1
	pos, line := start, 2
	for {
		end := strings.IndexByte(text[pos:], '\n')
		cur := text[pos:]
		if end >= 0 {
			cur = text[pos : pos+end]
		}
		if strings.TrimSuffix(cur, "\r") == delim {
			body := ""
			if end >= 0 {
				body = text[pos+end+1:]
			}
			fm := decodeBlock(text[start:pos], body, line+1)
			fm.head = text[:len(text)-len(body)]
			return fm
		}
		if end < 0 {
			return frontmatter{state: fmInvalid, problem: "the closing --- line is missing", bodyLine: line + 1}
		}
		pos += end + 1
		line++
	}
}

// decodeBlock parses the YAML text of a frontmatter block.
func decodeBlock(raw, body string, bodyLine int) frontmatter {
	fm := frontmatter{raw: raw, body: body, bodyLine: bodyLine}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		fm.state = fmInvalid
		fm.problem = "invalid YAML (" + firstLine(err.Error()) + ")"
		return fm
	}
	if doc.Kind == 0 {
		// An empty block is an empty mapping.
		fm.state = fmOK
		fm.node = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		return fm
	}
	root := doc.Content[0]
	if isNull(root) {
		fm.state = fmOK
		fm.node = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		return fm
	}
	if root.Kind != yaml.MappingNode {
		fm.state = fmInvalid
		fm.problem = "frontmatter is not a YAML mapping"
		return fm
	}
	if key, line, dup := duplicateKey(root); dup {
		fm.state = fmDuplicate
		fm.dupKey = key
		fm.dupLine = line + 1 // the opening --- is line 1
		return fm
	}
	fm.state = fmOK
	fm.node = root
	return fm
}

// duplicateKey finds the first repeated key in a mapping, at any depth.
func duplicateKey(n *yaml.Node) (string, int, bool) {
	switch n.Kind {
	case yaml.MappingNode:
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			if seen[k] {
				return k, n.Content[i].Line, true
			}
			seen[k] = true
			if key, line, dup := duplicateKey(n.Content[i+1]); dup {
				return key, line, true
			}
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if key, line, dup := duplicateKey(c); dup {
				return key, line, true
			}
		}
	}
	return "", 0, false
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return strings.TrimPrefix(l, "yaml: ")
}

// --- node helpers -----------------------------------------------------------

// mapGet returns the value node for key in a mapping, or nil.
func mapGet(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// isNull reports whether a node is a YAML null.
func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// blank applies §11.2 rule 1: a missing key, a null, an empty string and an
// empty list are all absent.
func blank(n *yaml.Node) bool {
	if n == nil {
		return true
	}
	switch n.Kind {
	case yaml.ScalarNode:
		return isNull(n) || (n.Tag == "!!str" && n.Value == "")
	case yaml.SequenceNode:
		return len(n.Content) == 0
	case yaml.AliasNode:
		return n.Alias == nil || blank(n.Alias)
	}
	return false
}

// deref follows a YAML alias.
func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// scalar returns a scalar node's text as written (a timestamp, number or
// boolean keeps its source form), and whether the node was a non-blank
// scalar.
func scalar(n *yaml.Node) (string, bool) {
	n = deref(n)
	if blank(n) || n.Kind != yaml.ScalarNode {
		return "", false
	}
	return n.Value, true
}

// isStr reports whether a scalar resolved to a YAML string.
func isStr(n *yaml.Node) bool {
	n = deref(n)
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str"
}

// items applies §11.2 rule 2: a list field holding one item is a list of
// one. Blank values yield nothing.
func items(n *yaml.Node) []*yaml.Node {
	n = deref(n)
	if blank(n) {
		return nil
	}
	if n.Kind == yaml.SequenceNode {
		out := make([]*yaml.Node, 0, len(n.Content))
		for _, c := range n.Content {
			out = append(out, deref(c))
		}
		return out
	}
	return []*yaml.Node{n}
}

// generic decodes a node into plain Go values (maps, slices, scalars) for
// keys this package does not define. Timestamps stay strings, so the value
// is what the author wrote.
func generic(n *yaml.Node) any {
	n = deref(n)
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			m[n.Content[i].Value] = generic(n.Content[i+1])
		}
		return m
	case yaml.SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			s = append(s, generic(c))
		}
		return s
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return nil
		case "!!bool":
			b, err := strconv.ParseBool(strings.ToLower(n.Value))
			if err == nil {
				return b
			}
		case "!!int":
			if i, err := strconv.ParseInt(n.Value, 0, 64); err == nil {
				return i
			}
		case "!!float":
			if f, err := strconv.ParseFloat(n.Value, 64); err == nil {
				return f
			}
		}
		return n.Value
	}
	return nil
}
