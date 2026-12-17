package okf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/memory"
)

// Code written against the memory.Document forms of the API keeps
// working.

func TestCompat_DocumentForms(t *testing.T) {
	b := loadBundle(t)
	if len(b.Concepts) != len(b.All) {
		t.Fatalf("Concepts = %d, All = %d", len(b.Concepts), len(b.All))
	}
	doc, ok := b.Concept("references/metrics/mrr")
	if !ok || doc.Metadata[MetaType] != "Metric" || doc.Metadata[MetaTimestamp] != "2026-06-04T10:00:00Z" {
		t.Fatalf("Concept = %+v, %v", doc.Metadata, ok)
	}
	if _, ok := b.Concept("missing"); ok {
		t.Error("an unknown id was found")
	}
	if got := ParseCitations("# Citations\n\n- [1] [Doc](https://x)\n"); len(got) != 1 || got[0].Target != "https://x" {
		t.Errorf("ParseCitations = %+v", got)
	}
}

func TestCompat_MarshalDocument(t *testing.T) {
	doc := memory.Document{
		ID:   "metrics/arr",
		Text: "# Definition\n\nAnnual recurring revenue.\n",
		Metadata: map[string]string{
			MetaType: "Metric", MetaTitle: "ARR", MetaDesc: "Yearly MRR.",
			MetaTags: "metric, revenue", MetaTimestamp: "2026-01-02T00:00:00Z",
			MetaExtraPrefix + "x-owner": "finance",
		},
	}
	data := Marshal(doc)
	reloaded := loadMap(t, map[string]string{"metrics/arr.md": string(data)}).All
	if len(reloaded) != 1 {
		t.Fatalf("Marshal output did not load as one concept:\n%s", data)
	}
	c := reloaded[0]
	if c.Type != "Metric" || c.Title != "ARR" || strings.Join(c.Tags, "|") != "metric|revenue" ||
		c.GeneratedAt() != "2026-01-02T00:00:00Z" || c.Extensions["x-owner"] != "finance" ||
		!strings.Contains(c.Body, "Annual recurring revenue.") {
		t.Errorf("round trip = %+v\n%s", c, data)
	}
	if Marshal(memory.Document{ID: "x", Text: "no type"}) != nil {
		t.Error("a document without a type must not marshal")
	}
}

func TestCompat_WriteBundleAppliesDocumentEdits(t *testing.T) {
	b := loadBundle(t)
	for i := range b.Concepts {
		if b.Concepts[i].ID == "references/metrics/mrr" {
			md := make(map[string]string, len(b.Concepts[i].Metadata))
			for k, v := range b.Concepts[i].Metadata {
				md[k] = v
			}
			md[MetaDesc] = "Edited through the document form."
			b.Concepts[i].Metadata = md
		}
	}
	b.Concepts = append(b.Concepts, memory.Document{
		ID: "references/metrics/arr", Text: "Annual.\n",
		Metadata: map[string]string{MetaType: "Metric", MetaTitle: "ARR"},
	})

	out := t.TempDir()
	if err := WriteBundle(out, b); err != nil {
		t.Fatal(err)
	}
	edited, err := os.ReadFile(filepath.Join(out, "references/metrics/mrr.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(edited), "description: Edited through the document form.") ||
		!strings.Contains(string(edited), "stale_after:") {
		t.Errorf("edited concept:\n%s", edited)
	}
	original, _ := os.ReadFile(filepath.Join(bundlePath(), "tables/subscriptions.md"))
	untouched, _ := os.ReadFile(filepath.Join(out, "tables/subscriptions.md"))
	if string(original) != string(untouched) {
		t.Error("an unedited concept was not written back byte for byte")
	}
	added, err := os.ReadFile(filepath.Join(out, "references/metrics/arr.md"))
	if err != nil || !strings.Contains(string(added), "type: Metric") {
		t.Errorf("added concept: %s, %v", added, err)
	}
}

func TestCompat_WriteBundleKeepsTypedEdits(t *testing.T) {
	b := loadBundle(t)
	c, ok := b.Lookup("references/metrics/mrr")
	if !ok {
		t.Fatal("concept not found")
	}
	c.Description = "Edited through the typed concept."
	c.Status = StatusDeprecated
	c.SupersededBy = "/references/metrics/arpu.md"
	c.Verified = append(c.Verified, Verification{By: "human:ana", At: "2026-12-13T10:00:00Z"})

	out := t.TempDir()
	if err := WriteBundle(out, b); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadBundle(out)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.Lookup("references/metrics/mrr")
	if !ok {
		t.Fatal("concept not written")
	}
	if got.Description != "Edited through the typed concept." || got.Status != StatusDeprecated ||
		got.SupersededBy != "/references/metrics/arpu.md" || len(got.Verified) != len(c.Verified) {
		t.Errorf("typed edits lost: description %q, status %q, superseded_by %q, verified %d of %d",
			got.Description, got.Status, got.SupersededBy, len(got.Verified), len(c.Verified))
	}
}

func TestCompat_WriteBundleAppliesInPlaceDocumentEdits(t *testing.T) {
	b := loadBundle(t)
	for i := range b.Concepts {
		if b.Concepts[i].ID == "references/metrics/mrr" {
			b.Concepts[i].Metadata[MetaDesc] = "Edited in place."
		}
	}
	out := t.TempDir()
	if err := WriteBundle(out, b); err != nil {
		t.Fatal(err)
	}
	edited, err := os.ReadFile(filepath.Join(out, "references/metrics/mrr.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(edited), "description: Edited in place.") {
		t.Errorf("edited concept:\n%s", edited)
	}
}
