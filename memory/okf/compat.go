package okf

import (
	"maps"
	"strings"

	"github.com/YasserCR/galdor/pkg/memory"
)

// The memory.Document forms of the API, kept so code written against
// them still compiles and behaves as before.

// MetaTimestamp is the metadata key of a concept's generation time.
//
// Deprecated: use MetaGeneratedAt, which holds generated.at or, when it
// is absent, a v0.1 timestamp.
const MetaTimestamp = MetaGeneratedAt

// ParseCitations extracts the entries of a v0.1 `# Citations` body
// section.
//
// Deprecated: use Bundle.Citations, which reads v0.3 footnotes and falls
// back to this list, or ParseLegacyCitations.
func ParseCitations(body string) []Citation { return ParseLegacyCitations(body) }

// Concept returns the memory.Document form of the concept with the given
// id, and whether the bundle has it.
//
// Deprecated: use Lookup for the typed concept; its Document method gives
// this form.
func (b *Bundle) Concept(id string) (memory.Document, bool) {
	c, ok := b.Lookup(id)
	if !ok {
		return memory.Document{}, false
	}
	return c.Document(), true
}

// Marshal renders a concept given in its memory.Document form as an OKF
// file. It returns nil for a document without a type, which is not a
// concept.
//
// Deprecated: use MarshalConcept, which keeps a loaded concept's
// frontmatter as written.
func Marshal(doc memory.Document) []byte {
	data, err := MarshalConcept(conceptFromDocument(doc))
	if err != nil {
		return nil
	}
	return data
}

// conceptFromDocument builds a concept from its memory.Document form.
func conceptFromDocument(doc memory.Document) *Concept {
	id := doc.ID
	if id == "" {
		id = strings.TrimSuffix(doc.Source, ".md")
	}
	return applyDocument(&Concept{ID: id}, doc)
}

// applyDocument returns a copy of c with the fields that doc, a
// memory.Document form of c, changes. Fields the form leaves as c has
// them keep their typed values.
func applyDocument(c *Concept, doc memory.Document) *Concept {
	before := c.Document()
	out := *c
	changed := func(key string) (string, bool) {
		v := doc.Metadata[key]
		return v, v != before.Metadata[key]
	}
	if v, ok := changed(MetaType); ok {
		out.Type = v
	}
	if v, ok := changed(MetaTitle); ok {
		out.Title = v
	}
	if v, ok := changed(MetaDesc); ok {
		out.Description = v
	}
	if v, ok := changed(MetaTags); ok {
		out.Tags = splitDocumentList(v)
	}
	if v, ok := changed(MetaResource); ok {
		out.Resource = v
	}
	if v, ok := changed(MetaStatus); ok {
		out.Status = v
	}
	if v, ok := changed(MetaStaleAfter); ok {
		out.StaleAfter = v
	}
	if v, ok := changed(MetaSupersededBy); ok {
		out.SupersededBy = v
	}
	at, atChanged := changed(MetaGeneratedAt)
	by, byChanged := changed(MetaGeneratedBy)
	if atChanged || byChanged {
		g := Generated{}
		if c.Generated != nil {
			g = *c.Generated
		}
		if atChanged {
			g.At = at
		}
		if byChanged {
			g.By = by
		}
		if g.By == "" && c.Generated == nil {
			// generated needs a by (§5.1); a bare time stays the v0.1
			// timestamp, which readers fall back to.
			out.Timestamp = g.At
		} else {
			out.Generated = &g
			if atChanged {
				out.Timestamp = ""
			}
		}
	}
	for key, v := range doc.Metadata {
		name, ok := strings.CutPrefix(key, MetaExtraPrefix)
		if !ok || v == before.Metadata[key] {
			continue
		}
		out.Extensions = maps.Clone(out.Extensions)
		if out.Extensions == nil {
			out.Extensions = map[string]any{}
		}
		out.Extensions[name] = v
	}
	for key := range before.Metadata {
		name, ok := strings.CutPrefix(key, MetaExtraPrefix)
		if _, kept := doc.Metadata[key]; ok && !kept {
			out.Extensions = maps.Clone(out.Extensions)
			delete(out.Extensions, name)
		}
	}
	if doc.Text != before.Text {
		out.Body = doc.Text
	}
	return &out
}

// splitDocumentList splits a list value of a memory.Document: joined
// with ListSep, or, as documents built for v0.2 joined them, with commas.
func splitDocumentList(s string) []string {
	if strings.Contains(s, ListSep) {
		return SplitList(s)
	}
	var out []string
	for _, t := range strings.Split(s, ",") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// sameDocument reports whether two memory.Document forms are equal.
func sameDocument(a, b memory.Document) bool {
	return a.ID == b.ID && a.Text == b.Text && maps.Equal(a.Metadata, b.Metadata)
}

// documentID is the concept id a document stands for: its ID, or its
// source path without the extension.
func documentID(d memory.Document) string {
	if d.ID != "" {
		return d.ID
	}
	return strings.TrimSuffix(d.Source, ".md")
}

// conceptsToWrite returns the concepts WriteBundle writes: All, with the
// changes made to their forms in the deprecated Concepts field applied,
// and a new concept for each document there that All lacks. A document is
// a change when it differs from the form LoadBundle read, so edits made
// to the typed concepts in All are kept.
func (b *Bundle) conceptsToWrite() []*Concept {
	if len(b.Concepts) == 0 {
		return b.All
	}
	byID := make(map[string]memory.Document, len(b.Concepts))
	var order []string
	for _, d := range b.Concepts {
		id := documentID(d)
		if _, dup := byID[id]; !dup {
			order = append(order, id)
		}
		byID[id] = d
	}
	out := make([]*Concept, 0, len(b.All)+len(b.Concepts))
	seen := make(map[string]bool, len(b.All))
	for _, c := range b.All {
		seen[c.ID] = true
		if d, ok := byID[c.ID]; ok {
			base, read := b.loaded[c.ID]
			if !read {
				base = c.Document()
			}
			if !sameDocument(d, base) {
				c = applyDocument(c, d)
			}
		}
		out = append(out, c)
	}
	for _, id := range order {
		if !seen[id] {
			out = append(out, conceptFromDocument(byID[id]))
		}
	}
	return out
}
