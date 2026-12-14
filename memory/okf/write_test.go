package okf

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarshal_UnchangedIsByteIdentical(t *testing.T) {
	b := loadBundle(t)
	for _, c := range b.All {
		want, err := os.ReadFile(filepath.Join(bundlePath(), filepath.FromSlash(c.ID)+".md"))
		if err != nil {
			t.Fatal(err)
		}
		got, err := MarshalConcept(c)
		if err != nil {
			t.Fatalf("Marshal(%s): %v", c.ID, err)
		}
		if string(got) != string(want) {
			t.Errorf("Marshal(%s) changed an untouched file:\n%s", c.ID, got)
		}
	}
}

const editSrc = "---\n" +
	"# Owned by the data team.\n" +
	"type: Metric\n" +
	"title:   MRR   # spacing kept\n" +
	"tags: [revenue]\n" +
	"generated: { by: a/1, at: \"2026-06-01T00:00:00Z\" }\n" +
	"\n" +
	"# Review history below.\n" +
	"verified:\n" +
	"  - { by: \"human:ana\", at: \"2026-06-02T00:00:00Z\", x-acme-ticket: T-1 }\n" +
	"x-acme-owner: data-team\n" +
	"x-acme-lineage: { upstream: [a, b] }\n" +
	"---\n" +
	"\n" +
	"Body.\n"

func TestMarshal_RewritesOnlyChangedKeys(t *testing.T) {
	b := loadMap(t, map[string]string{"m.md": editSrc})
	c := b.All[0]
	c.Status = StatusDeprecated
	c.SupersededBy = "/metrics/mrr_v2.md"
	c.Verified = append(c.Verified, Verification{By: "process:nightly", At: "2026-06-03T00:00:00Z"})
	delete(c.Extensions, "x-acme-owner")

	got, err := MarshalConcept(c)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := "---\n" +
		"# Owned by the data team.\n" +
		"type: Metric\n" +
		"title:   MRR   # spacing kept\n" +
		"tags: [revenue]\n" +
		"generated: { by: a/1, at: \"2026-06-01T00:00:00Z\" }\n" +
		"\n" +
		"# Review history below.\n" +
		"verified:\n" +
		"  - {by: 'human:ana', at: \"2026-06-02T00:00:00Z\", x-acme-ticket: T-1}\n" +
		"  - {by: 'process:nightly', at: \"2026-06-03T00:00:00Z\"}\n" +
		"x-acme-lineage: { upstream: [a, b] }\n" +
		"status: deprecated\n" +
		"superseded_by: /metrics/mrr_v2.md\n" +
		"---\n" +
		"\n" +
		"Body.\n"
	if string(got) != want {
		t.Fatalf("Marshal:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarshal_ExtensionsPreserved(t *testing.T) {
	b := loadMap(t, map[string]string{"m.md": editSrc})
	c := b.All[0]
	c.Title = "Monthly Recurring Revenue"
	got, err := MarshalConcept(c)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	reloaded := loadMap(t, map[string]string{"m.md": string(got)}).All[0]
	if reloaded.Title != "Monthly Recurring Revenue" {
		t.Fatalf("title = %q", reloaded.Title)
	}
	if reloaded.Extensions["x-acme-owner"] != "data-team" {
		t.Fatalf("top-level extension lost: %+v", reloaded.Extensions)
	}
	if reloaded.Verified[0].Extensions["x-acme-ticket"] != "T-1" {
		t.Fatalf("nested extension lost: %+v", reloaded.Verified[0])
	}
	if !strings.Contains(string(got), "# Review history below.") {
		t.Fatalf("comment lost:\n%s", got)
	}
}

func TestMarshal_NewConcept(t *testing.T) {
	count := int64(5000)
	c := &Concept{
		ID:          "computations/revenue",
		Type:        TypeAttestedComputation,
		Title:       "Revenue for fiscal year",
		Tags:        []string{"finance", "2026"},
		Status:      StatusStable,
		Generated:   &Generated{By: "reference_agent/1.0", At: "2026-06-20T14:00:00Z"},
		Verified:    []Verification{{By: "human:ana", At: "2026-06-25T09:00:00Z"}},
		StaleAfter:  "2026-12-31",
		Runtime:     "bigquery",
		Parameters:  []Parameter{{Name: "year", Type: "integer", Required: true}},
		Executor:    &Executor{Resource: "/references/run.md", Receipt: []string{"job_id", "executed_sql"}},
		Attester:    &Attester{Resource: "/references/check.py"},
		Sources:     []Source{{ID: "policy", Resource: "https://wiki.acme/rev", UsageCount: &count}},
		UsageWindow: &Window{From: "2026-06-01T00:00:00Z", To: "2026-06-30T00:00:00Z"},
		Extensions:  map[string]any{"x-acme-owner": "fpa"},
		Body:        "# Computation\n\n```sql\nSELECT 1\n```\n",
	}
	got, err := MarshalConcept(c)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := "---\n" +
		"type: Attested Computation\n" +
		"title: Revenue for fiscal year\n" +
		"tags: [finance, \"2026\"]\n" +
		"status: stable\n" +
		"generated: {by: reference_agent/1.0, at: \"2026-06-20T14:00:00Z\"}\n" +
		"verified:\n" +
		"  - {by: 'human:ana', at: \"2026-06-25T09:00:00Z\"}\n" +
		"stale_after: \"2026-12-31\"\n" +
		"runtime: bigquery\n" +
		"parameters:\n" +
		"  - {name: year, type: integer, required: true}\n" +
		"executor:\n" +
		"  resource: /references/run.md\n" +
		"  receipt: [job_id, executed_sql]\n" +
		"attester:\n" +
		"  resource: /references/check.py\n" +
		"sources:\n" +
		"  - id: policy\n" +
		"    resource: https://wiki.acme/rev\n" +
		"    usage_count: 5000\n" +
		"usage_window: {from: \"2026-06-01T00:00:00Z\", to: \"2026-06-30T00:00:00Z\"}\n" +
		"x-acme-owner: fpa\n" +
		"---\n" +
		"\n" +
		"# Computation\n\n```sql\nSELECT 1\n```\n"
	if string(got) != want {
		t.Fatalf("Marshal:\n%s\nwant:\n%s", got, want)
	}
	// The rendered file reads back to the same values.
	r := loadMap(t, map[string]string{"computations/revenue.md": string(got)}).All[0]
	if r.Tags[1] != "2026" || *r.Sources[0].UsageCount != 5000 || !r.Parameters[0].Required || r.Trust() != TrustHumanReviewed {
		t.Fatalf("reloaded = %+v", r)
	}
}

func TestMarshal_FlowFrontmatterRebuilt(t *testing.T) {
	b := loadMap(t, map[string]string{"a.md": "---\n{type: Note, title: A, x-k: 1}\n---\nbody\n"})
	c := b.All[0]
	c.Title = "B"
	got, err := MarshalConcept(c)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	r := loadMap(t, map[string]string{"a.md": string(got)}).All[0]
	if r.Title != "B" || r.Extensions["x-k"] != int64(1) || r.Body != "body\n" {
		t.Fatalf("reloaded = %+v from\n%s", r, got)
	}
}

func TestMarshal_NoType(t *testing.T) {
	if _, err := MarshalConcept(&Concept{ID: "x"}); !errors.Is(err, ErrNoType) {
		t.Fatalf("err = %v, want ErrNoType", err)
	}
}

func TestWriteBundle_RoundTrip(t *testing.T) {
	src := loadBundle(t)
	dir := t.TempDir()
	if err := WriteBundle(dir, src); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	// Concepts and the root index (bundle metadata) come back byte for byte.
	paths := make([]string, 0, 2+len(fixtureConcepts))
	paths = append(paths, "index.md", "references/metrics/index.md")
	for _, id := range fixtureConcepts {
		paths = append(paths, id+".md")
	}
	for _, p := range paths {
		want, _ := os.ReadFile(filepath.Join(bundlePath(), filepath.FromSlash(p)))
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if string(got) != string(want) {
			t.Errorf("%s changed in round trip:\n%s", p, got)
		}
	}
	out, err := LoadBundle(dir)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	srcLog, outLog := src.Logs[""], out.Logs[""]
	if len(outLog.Entries) != len(srcLog.Entries) {
		t.Fatalf("root log entries = %d, want %d", len(outLog.Entries), len(srcLog.Entries))
	}
	for i := range srcLog.Entries {
		if outLog.Entries[i] != srcLog.Entries[i] {
			t.Fatalf("log entry %d changed:\n got %+v\nwant %+v", i, outLog.Entries[i], srcLog.Entries[i])
		}
	}
	// The written bundle holds no assets (they are not bundle content), so
	// the attester path now dangles; everything else is clean.
	for _, p := range out.ValidateAt(validateNow) {
		if p.Code != "W116" {
			t.Errorf("unexpected finding after round trip: %v", p)
		}
	}
}

func TestWriteBundle_RootMetadataEdited(t *testing.T) {
	b := loadMap(t, map[string]string{
		"index.md": "---\nokf_version: \"0.2\"\n# keep me\nx-acme-team: fpa\n---\n\n# Contents\n",
		"a.md":     "---\ntype: Note\n---\n",
	})
	idx := b.Indexes[""]
	idx.Version = SpecVersion
	idx.License = "CC-BY-4.0"
	b.Indexes[""] = idx
	dir := t.TempDir()
	if err := WriteBundle(dir, b); err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "index.md"))
	want := "---\nokf_version: \"0.3\"\n# keep me\nx-acme-team: fpa\nlicense: CC-BY-4.0\n---\n\n# Contents\n"
	if string(got) != want {
		t.Fatalf("index.md:\n%s\nwant:\n%s", got, want)
	}
}
