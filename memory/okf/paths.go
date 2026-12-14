package okf

import (
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Link and path resolution (§6). A value with a URI scheme is an absolute
// URL. A value starting with "/" resolves from the bundle root; any other
// value resolves from the directory of the file that contains it. A value
// that resolves outside the bundle root is external and is never read.

// resolveKind classifies a resolved link target or path field value.
type resolveKind int

const (
	// resolveExternal: a URL, or a location outside the bundle root.
	resolveExternal resolveKind = iota
	// resolveFound: a file or directory in the bundle.
	resolveFound
	// resolveFallback: a bare path field that resolves only from the
	// bundle root, through the v0.2 compatibility rule (§6.2).
	resolveFallback
	// resolveMissing: an in-bundle location where nothing exists.
	resolveMissing
)

var schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

// bundleIndex is what resolution needs to know about a bundle: which files
// and directories exist, and whether the v0.2 root fallback applies.
type bundleIndex struct {
	files map[string]bool // bundle-relative file paths
	dirs  map[string]bool // bundle-relative directory paths ("" = root)
	// rootFallback enables §6.2's v0.2 compatibility rule: the bundle
	// declares okf_version 0.2 or earlier, or no version.
	rootFallback bool
}

// resolve resolves value as written in the file at from (bundle-relative).
// field selects path-field rules, which add the v0.2 root fallback. It
// returns the bundle-relative target path (without any fragment or query)
// and its kind.
func (ix *bundleIndex) resolve(from, value string, field bool) (string, resolveKind) {
	value = strings.TrimSpace(value)
	if schemeRe.MatchString(value) || strings.HasPrefix(value, "//") {
		return "", resolveExternal
	}
	clean := value
	if i := strings.IndexAny(clean, "#?"); i >= 0 {
		clean = clean[:i]
	}
	if u, err := url.PathUnescape(clean); err == nil {
		clean = u
	}
	if clean == "" {
		return from, resolveFound
	}
	base := path.Dir(from)
	if strings.HasPrefix(clean, "/") {
		base = "."
	}
	target, ok := inBundle(path.Join(base, strings.TrimLeft(clean, "/")))
	if !ok {
		return "", resolveExternal
	}
	if ix.exists(target) {
		return target, resolveFound
	}
	if field && ix.rootFallback && !strings.HasPrefix(clean, "/") {
		if alt, ok := inBundle(clean); ok && ix.exists(alt) {
			return alt, resolveFallback
		}
	}
	return target, resolveMissing
}

// inBundle cleans a joined path and reports whether it stays under the
// bundle root. The root itself is "".
func inBundle(p string) (string, bool) {
	p = path.Clean(p)
	if p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
		return "", false
	}
	if p == "." {
		return "", true
	}
	return p, true
}

func (ix *bundleIndex) exists(p string) bool {
	return p == "" || ix.files[p] || ix.dirs[p]
}

// rootFallbackFor reports whether a declared okf_version enables the v0.2
// compatibility rules (§12.1): no version, a version that does not parse,
// or 0.2 and earlier.
func rootFallbackFor(version string) bool {
	v, ok := versionTuple(version)
	if !ok {
		return true
	}
	return compareVersion(v, []int{0, 2}) <= 0
}

// versionTuple parses a dotted version ("0.3") into its numbers.
func versionTuple(s string) ([]int, bool) {
	if s == "" {
		return nil, false
	}
	parts := strings.Split(s, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func compareVersion(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// --- Markdown body ----------------------------------------------------------

var (
	// inlineLinkRe matches [text](target "title"); images are excluded by
	// the caller, which checks for a preceding "!".
	inlineLinkRe = regexp.MustCompile(`\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	// refDefRe matches a reference-style link definition, [label]: target.
	// Footnote definitions ([^label]: text) are not links.
	refDefRe   = regexp.MustCompile(`^ {0,3}\[([^\]^][^\]]*)\]:\s*<?([^\s>]+)>?`)
	footnoteRe = regexp.MustCompile(`\[\^([^\]\s]+)\]`)
	inlineCode = regexp.MustCompile("`[^`]*`")
	atxRe      = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
)

// proseLine is one body line outside fenced and indented code, with inline
// code spans removed. n is its 0-based offset in the body.
type proseLine struct {
	n    int
	text string
}

// proseLines returns the body lines that can carry links and footnotes.
func proseLines(body string) []proseLine {
	var out []proseLine
	fence := ""
	for i, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		stripped := strings.TrimLeft(line, " \t")
		if fence == "" && (strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~")) {
			fence = stripped[:3]
			continue
		}
		if fence != "" {
			if strings.HasPrefix(stripped, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			continue
		}
		out = append(out, proseLine{n: i, text: inlineCode.ReplaceAllString(line, "")})
	}
	return out
}

// bodyLink is one link target found in a body.
type bodyLink struct {
	target string
	line   int // 0-based offset in the body
}

// bodyLinks extracts the targets of inline and reference-style links (§6.1),
// in document order. Image embeds, wikilinks and in-page anchors are not
// links between files.
func bodyLinks(body string) []bodyLink {
	var out []bodyLink
	for _, pl := range proseLines(body) {
		if m := refDefRe.FindStringSubmatch(pl.text); m != nil {
			if !strings.HasPrefix(m[2], "#") {
				out = append(out, bodyLink{target: m[2], line: pl.n})
			}
			continue
		}
		for _, loc := range inlineLinkRe.FindAllStringSubmatchIndex(pl.text, -1) {
			if loc[0] > 0 && pl.text[loc[0]-1] == '!' {
				continue
			}
			t := pl.text[loc[2]:loc[3]]
			if strings.HasPrefix(t, "#") {
				continue
			}
			out = append(out, bodyLink{target: t, line: pl.n})
		}
	}
	return out
}

// footnoteRef is one footnote label used in a body.
type footnoteRef struct {
	label string
	line  int
}

// footnotes returns each distinct footnote label in order of first use.
func footnotes(body string) []footnoteRef {
	var out []footnoteRef
	seen := make(map[string]bool)
	for _, pl := range proseLines(body) {
		for _, m := range footnoteRe.FindAllStringSubmatch(pl.text, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, footnoteRef{label: m[1], line: pl.n})
			}
		}
	}
	return out
}

// section is a run of body text under one heading.
type section struct {
	heading string
	text    string
}

// splitByHeading splits a body at its top-level "# " headings, ignoring
// lines inside fenced code. Text before the first heading becomes a section
// with an empty heading.
func splitByHeading(body string) []section {
	lines := strings.Split(body, "\n")
	var out []section
	cur := section{}
	var buf []string
	flush := func() {
		cur.text = strings.TrimSpace(strings.Join(buf, "\n"))
		if cur.heading != "" || cur.text != "" {
			out = append(out, cur)
		}
		buf = buf[:0]
	}
	fence := ""
	for _, line := range lines {
		stripped := strings.TrimLeft(line, " \t")
		switch {
		case fence == "" && (strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~")):
			fence = stripped[:3]
		case fence != "":
			if strings.HasPrefix(stripped, fence) {
				fence = ""
			}
		default:
			if m := atxRe.FindStringSubmatch(strings.TrimSuffix(line, "\r")); m != nil && len(m[1]) == 1 {
				flush()
				cur = section{heading: m[2]}
				continue
			}
		}
		buf = append(buf, line)
	}
	flush()
	if len(out) == 0 {
		return []section{{text: strings.TrimSpace(body)}}
	}
	return out
}

// CodeBlock is a fenced code block taken from a concept body.
type CodeBlock struct {
	// Info is the fence's info string, conventionally the language.
	Info string
	Code string
}

// computationBlocks returns the fenced code blocks of the body's
// Computation section (§10.3): the section starts at a heading named
// Computation at any ATX level and ends at the next heading of the same or
// a higher level.
func computationBlocks(body string) []CodeBlock {
	var out []CodeBlock
	level := 0
	fence := ""
	var cur *CodeBlock
	var code []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSuffix(line, "\r")
		stripped := strings.TrimLeft(line, " \t")
		if fence != "" {
			if strings.HasPrefix(stripped, fence) {
				fence = ""
				if cur != nil {
					cur.Code = strings.Join(code, "\n")
					out = append(out, *cur)
					cur = nil
				}
				continue
			}
			if cur != nil {
				code = append(code, line)
			}
			continue
		}
		if strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~") {
			fence = stripped[:3]
			if level > 0 {
				cur = &CodeBlock{Info: strings.TrimSpace(strings.TrimLeft(stripped, "`~"))}
				code = code[:0]
			}
			continue
		}
		if m := atxRe.FindStringSubmatch(line); m != nil {
			depth := len(m[1])
			if level > 0 && depth <= level {
				break
			}
			if level == 0 && strings.EqualFold(strings.TrimSpace(m[2]), "computation") {
				level = depth
			}
		}
	}
	return out
}
