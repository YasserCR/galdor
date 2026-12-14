package okf

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNewReadTool_ReadsConceptInFull(t *testing.T) {
	b := loadBundle(t)
	tl, err := NewReadTool(b)
	if err != nil {
		t.Fatalf("NewReadTool: %v", err)
	}
	if tl.Name() != "okf_read" {
		t.Fatalf("tool name = %q", tl.Name())
	}
	out, err := tl.Execute(context.Background(), ReadInput{ID: "references/metrics/mrr"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	c, _ := b.Lookup("references/metrics/mrr")
	if out.ConceptID != "references/metrics/mrr" || out.Type != "Metric" || out.Title != "MRR (Monthly Recurring Revenue)" {
		t.Errorf("identity = %q %q %q", out.ConceptID, out.Type, out.Title)
	}
	if out.Body != c.Body || out.Truncated {
		t.Errorf("body differs from the concept's, or is marked truncated")
	}
	if out.Status != "stable" || out.Trust != "machine-confirmed" || out.StaleAfter != "2027-06-30T00:00:00Z" {
		t.Errorf("status/trust/stale_after = %q %q %q", out.Status, out.Trust, out.StaleAfter)
	}
	if want := []string{"tables/subscriptions", "computations/mrr_total"}; !reflect.DeepEqual(out.Links, want) {
		t.Errorf("Links = %v, want %v", out.Links, want)
	}

	// The concept it links to lists it among the concepts linking back.
	sub, err := tl.Execute(context.Background(), ReadInput{ID: "tables/subscriptions"})
	if err != nil {
		t.Fatalf("Execute(subscriptions): %v", err)
	}
	if want := []string{"computations/mrr_total", "references/metrics/mrr"}; !reflect.DeepEqual(sub.LinkedFrom, want) {
		t.Errorf("LinkedFrom = %v, want %v", sub.LinkedFrom, want)
	}
}

func TestNewReadTool_AcceptsPathForms(t *testing.T) {
	b := loadBundle(t)
	tl, err := NewReadTool(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"references/metrics/mrr.md",
		"./references/metrics/mrr",
		"/references/metrics/mrr",
		" references/metrics/mrr ",
	} {
		out, err := tl.Execute(context.Background(), ReadInput{ID: id})
		if err != nil {
			t.Errorf("Execute(%q): %v", id, err)
			continue
		}
		if out.ConceptID != "references/metrics/mrr" {
			t.Errorf("Execute(%q) read %q", id, out.ConceptID)
		}
	}
}

func TestNewReadTool_UnknownConcept(t *testing.T) {
	b := loadBundle(t)
	tl, err := NewReadTool(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"does/not/exist", "../outside", ""} {
		_, err := tl.Execute(context.Background(), ReadInput{ID: id})
		if err == nil || !strings.Contains(err.Error(), "path inside the bundle") {
			t.Errorf("Execute(%q) err = %v, want one that says what a concept id is", id, err)
		}
	}
}

func TestNewReadTool_SchemaAndJSON(t *testing.T) {
	b := loadBundle(t)
	tl, err := NewReadTool(b)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := json.Marshal(tl.Schema())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(schema), `"required":["id"]`) {
		t.Errorf("schema does not require id: %s", schema)
	}
	out, err := tl.ExecuteJSON(context.Background(), json.RawMessage(`{"id":"tables/subscriptions"}`))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"concept_id", "type", "title", "body", "trust", "linked_from"} {
		if _, ok := got[key]; !ok {
			t.Errorf("output lacks %q: %s", key, out)
		}
	}
}

func TestCapBody(t *testing.T) {
	short := "hello"
	if got, cut := capBody(short); got != short || cut {
		t.Errorf("capBody(short) = %q, %v", got, cut)
	}
	// A multi-byte rune straddles the cap: the cut must not split it.
	long := strings.Repeat("a", maxReadBody-1) + "é" + strings.Repeat("b", 10)
	got, cut := capBody(long)
	if !cut || len(got) > maxReadBody || !utf8.ValidString(got) {
		t.Errorf("capBody(long): len %d, cut %v, valid %v", len(got), cut, utf8.ValidString(got))
	}
	if got != strings.Repeat("a", maxReadBody-1) {
		t.Errorf("capBody(long) kept part of the split rune")
	}
}

// TestToolsDescribeOnlyThemselves checks that no okf tool names another
// in what the model reads: its description, its input schema or its
// errors. Each tool can be registered without the others, and a model
// told about a tool it was not given may try to call it.
func TestToolsDescribeOnlyThemselves(t *testing.T) {
	search, err := NewSearchTool(openStore(t))
	if err != nil {
		t.Fatal(err)
	}
	browse, err := NewBrowseTool(loadBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	read, err := NewReadTool(loadBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := read.Execute(context.Background(), ReadInput{ID: "does/not/exist"})
	if readErr == nil {
		t.Fatal("reading a missing concept did not fail")
	}
	type view struct{ name, text string }
	views := []view{
		{search.Name(), search.Description() + mustJSON(t, search.Schema())},
		{browse.Name(), browse.Description() + mustJSON(t, browse.Schema())},
		{read.Name(), read.Description() + mustJSON(t, read.Schema()) + readErr.Error()},
	}
	for _, v := range views {
		for _, other := range views {
			if other.name != v.name && strings.Contains(v.text, other.name) {
				t.Errorf("%s names %s: %q", v.name, other.name, v.text)
			}
		}
	}
}

// TestSearchAndBrowseKeepTheirDefinitions pins what okf_search and
// okf_browse send the model to their v1.9.0 form. A replay fixture's
// fingerprint covers each tool's description and schema, so any change
// here breaks the fixtures users have recorded with these tools.
func TestSearchAndBrowseKeepTheirDefinitions(t *testing.T) {
	search, err := NewSearchTool(openStore(t))
	if err != nil {
		t.Fatal(err)
	}
	browse, err := NewBrowseTool(loadBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, desc, wantDesc, schema, wantSchema string
	}{
		{
			search.Name(), search.Description(),
			"Search the Open Knowledge Format bundle for concepts relevant to a query. " +
				"Optionally filter by concept type (e.g. Metric, \"Warehouse Table\"), tag, " +
				"generation time, current status, minimum trust tier or freshness. " +
				"Each hit reports its status, trust tier and replacement when deprecated.",
			mustJSON(t, search.Schema()),
			`{"type":"object","properties":{"current_only":{"type":"boolean"},"fresh_only":{"type":"boolean"},` +
				`"k":{"type":"integer"},"min_trust":{"type":"string"},"query":{"type":"string"},` +
				`"section":{"type":"string"},"since":{"type":"string"},"tag":{"type":"string"},` +
				`"type":{"type":"string"},"until":{"type":"string"}},"required":["query"],"additionalProperties":false}`,
		},
		{
			browse.Name(), browse.Description(),
			"Browse the Open Knowledge Format bundle's directory tree. Given a " +
				"directory (empty for the bundle root), returns its subdirectories, " +
				"the concepts directly inside it, and the directory's index. Use it " +
				"to explore what a bundle contains before searching.",
			mustJSON(t, browse.Schema()),
			`{"type":"object","properties":{"dir":{"type":"string"}},"additionalProperties":false}`,
		},
	} {
		if c.desc != c.wantDesc {
			t.Errorf("%s description changed:\n got %q\nwant %q", c.name, c.desc, c.wantDesc)
		}
		if c.schema != c.wantSchema {
			t.Errorf("%s schema changed:\n got %s\nwant %s", c.name, c.schema, c.wantSchema)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
