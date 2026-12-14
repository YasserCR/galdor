package okf

import (
	"context"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/YasserCR/galdor/pkg/tool"
)

// maxReadBody caps the body NewReadTool returns, so one oversized
// concept cannot flood the model's context.
const maxReadBody = 64 << 10

// ReadInput is the argument schema for the tool from NewReadTool.
type ReadInput struct {
	// ID is a concept id: the concept's path inside the bundle without
	// ".md", such as "tables/orders". A trailing ".md" is accepted.
	ID string `json:"id" jsonschema:"description=The concept id: its path inside the bundle without .md (for example tables/orders)."`
}

// ReadOutput is what NewReadTool returns: one concept in full.
type ReadOutput struct {
	ConceptID   string `json:"concept_id"`
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Status is the effective status (§5.4).
	Status string `json:"status,omitempty"`
	// Trust is the trust tier (§5.3).
	Trust string `json:"trust,omitempty"`
	// StaleAfter is the date after which the content needs checking.
	StaleAfter string `json:"stale_after,omitempty"`
	// SupersededBy names the concept that replaces a deprecated one.
	SupersededBy string `json:"superseded_by,omitempty"`
	// Body is the concept's Markdown after its frontmatter.
	Body string `json:"body"`
	// Truncated is true when Body was cut at 64 KiB.
	Truncated bool `json:"truncated,omitempty"`
	// Links are the concepts this one links to, in document order.
	Links []string `json:"links,omitempty"`
	// LinkedFrom are the concepts that link to this one.
	LinkedFrom []string `json:"linked_from,omitempty"`
}

// NewReadTool wraps a Bundle as a ReAct-callable tool that reads one
// concept in full: its body, its status and trust, and the concepts it
// links to and is linked from. It completes NewSearchTool, whose hits
// carry a one-line snippet, and NewBrowseTool, which lists concepts.
func NewReadTool(b *Bundle) (tool.Tool[ReadInput, ReadOutput], error) {
	return tool.NewTool(
		"okf_read",
		"Read one concept of the Open Knowledge Format bundle in full, given "+
			"its id: its body, status and trust tier, and the concepts it links "+
			"to and is linked from. Use it when a concept's title or a short "+
			"snippet is not enough to answer. Bodies longer than 64 KiB are cut "+
			"and marked truncated.",
		func(_ context.Context, in ReadInput) (ReadOutput, error) {
			id := conceptIDOf(in.ID)
			c, ok := b.Lookup(id)
			if !ok {
				return ReadOutput{}, fmt.Errorf("no concept %q in the bundle; a concept id is the concept's path inside the bundle without .md, such as tables/orders", in.ID)
			}
			body, truncated := capBody(c.Body)
			return ReadOutput{
				ConceptID:    c.ID,
				Type:         c.Type,
				Title:        c.DisplayTitle(),
				Description:  c.Description,
				Status:       c.EffectiveStatus(),
				Trust:        string(c.Trust()),
				StaleAfter:   c.StaleAfter,
				SupersededBy: c.SupersededBy,
				Body:         body,
				Truncated:    truncated,
				Links:        b.Outlinks(c.ID),
				LinkedFrom:   b.Inlinks(c.ID),
			}, nil
		},
	)
}

// conceptIDOf turns what a model may pass for a concept id ("./x.md",
// "/x", "x.md") into the id itself.
func conceptIDOf(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ".md")
	s = path.Clean("/" + s)
	return strings.TrimPrefix(s, "/")
}

// capBody cuts body at maxReadBody bytes, on a rune boundary.
func capBody(body string) (string, bool) {
	if len(body) <= maxReadBody {
		return body, false
	}
	cut := maxReadBody
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return body[:cut], true
}
