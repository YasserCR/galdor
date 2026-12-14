package okf

import (
	"regexp"
	"strconv"
	"strings"
)

// Citations and computations: the two places where a concept's body and its
// frontmatter meet.

// Citation attributes a concept's claims to a source.
type Citation struct {
	// Label is the footnote label ([^label]) that cites the source; it is
	// the join key into the concept's sources (§5.1). Empty for a v0.1
	// citation-list entry.
	Label string
	// Source is the sources entry whose id equals Label, or nil when the
	// footnote names no source.
	Source *Source
	// Number, Title and Target describe a v0.1 citation-list entry
	// (`[n] [title](target)` under a `# Citations` heading). Number is 0
	// when the entry was not numbered.
	Number int
	Title  string
	Target string
}

// Citations returns how a concept attributes its claims. For a v0.3
// concept that is one Citation per distinct footnote label, in order of
// first use, joined to the matching sources entry. A concept with no
// sources and no footnotes falls back to its v0.1 `# Citations` list
// (Appendix B).
func (b *Bundle) Citations(conceptID string) []Citation {
	c, ok := b.Lookup(conceptID)
	if !ok {
		return nil
	}
	return c.Citations()
}

// Citations is Bundle.Citations for one concept.
func (c *Concept) Citations() []Citation {
	refs := footnotes(c.Body)
	if len(refs) == 0 && len(c.Sources) == 0 {
		return ParseLegacyCitations(c.Body)
	}
	byID := make(map[string]*Source, len(c.Sources))
	for i := range c.Sources {
		if id := c.Sources[i].ID; id != "" {
			if _, dup := byID[id]; !dup {
				byID[id] = &c.Sources[i]
			}
		}
	}
	out := make([]Citation, 0, len(refs))
	for _, r := range refs {
		out = append(out, Citation{Label: r.label, Source: byID[r.label]})
	}
	return out
}

// legacyCitationRe matches a v0.1 citation line: an optional list bullet,
// an optional [n] number, then a Markdown link.
var legacyCitationRe = regexp.MustCompile(`^(?:[-*]\s+)?(?:\[(\d+)\]\s*)?\[([^\]]*)\]\(([^)]+)\)`)

// ParseLegacyCitations extracts the entries of a v0.1 `# Citations` body
// section. v0.3 replaced that list with sources and footnotes; consumers
// may still read it from older documents (Appendix B).
func ParseLegacyCitations(body string) []Citation {
	var out []Citation
	for _, sec := range splitByHeading(body) {
		if conventionalSection(sec.heading) != "citations" {
			continue
		}
		for _, line := range strings.Split(sec.text, "\n") {
			m := legacyCitationRe.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil {
				continue
			}
			n := 0
			if m[1] != "" {
				n, _ = strconv.Atoi(m[1])
			}
			out = append(out, Citation{Number: n, Title: m[2], Target: m[3]})
		}
	}
	return out
}

// ComputationSource is where an Attested Computation's computation lives
// (§10.3).
type ComputationSource struct {
	// Path is the bundle-relative file named by the computation field,
	// or "" for an inline computation.
	Path string
	// Info is the inline fence's info string (conventionally the
	// language); empty for a file.
	Info string
	// Code is the computation text: the file contents, or the first
	// fenced block of the Computation section.
	Code string
}

// Computation returns the computation of an Attested Computation concept
// (§10.3): the file its computation field names, or else the first fenced
// code block of its Computation section. ok is false when the concept is
// not an Attested Computation or the computation is missing, in which case
// the concept is not attestable.
func (b *Bundle) Computation(conceptID string) (ComputationSource, bool) {
	cs, ok := b.computations[conceptID]
	return cs, ok
}

// Attestable reports whether values from an Attested Computation may be
// shown as attested: the concept has a runtime, an attester and a
// computation (§10.2, §10.3). A consumer must also run the attester and
// see it pass before it shows a value as attested.
func (b *Bundle) Attestable(conceptID string) bool {
	c, ok := b.Lookup(conceptID)
	if !ok || c.Type != TypeAttestedComputation || c.Runtime == "" || c.Attester == nil {
		return false
	}
	_, ok = b.computations[conceptID]
	return ok
}

// locateComputations finds the computation of every Attested Computation
// concept and reads computation files, so the bundle holds no open file
// system after loading.
func (b *Bundle) locateComputations(read func(string) (string, error)) {
	for _, c := range b.All {
		if c.Type != TypeAttestedComputation {
			continue
		}
		if c.Computation != "" {
			target, kind := b.ix.resolve(c.ID+".md", c.Computation, true)
			if (kind != resolveFound && kind != resolveFallback) || !b.ix.files[target] {
				continue
			}
			code, err := read(target)
			if err != nil {
				b.Warnings = append(b.Warnings, c.ID+".md: computation "+c.Computation+": "+err.Error())
				continue
			}
			b.computations[c.ID] = ComputationSource{Path: target, Code: code}
			continue
		}
		if blocks := computationBlocks(c.Body); len(blocks) > 0 {
			b.computations[c.ID] = ComputationSource{Info: blocks[0].Info, Code: blocks[0].Code}
		}
	}
}
