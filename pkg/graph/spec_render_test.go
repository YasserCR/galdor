package graph

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// buildReviewLoop compiles START -> draft -> review, where review routes
// by label: "approve" ends the run, "reject" goes back to draft.
func buildReviewLoop(t *testing.T) *Runnable[counter] {
	t.Helper()
	r, err := New[counter]().
		AddNode("draft", noop).
		AddNode("review", noop).
		AddEdge(START, "draft").
		AddEdge("draft", "review").
		AddConditionalEdges("review", func(counter) string { return "approve" },
			map[string]string{"reject": "draft", "approve": END}).
		Compile()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestInspect_ListsBranchesSortedByLabel(t *testing.T) {
	t.Parallel()
	spec := buildReviewLoop(t).Inspect()
	if len(spec.ConditionalEdges) != 1 {
		t.Fatalf("ConditionalEdges = %+v, want one", spec.ConditionalEdges)
	}
	edge := spec.ConditionalEdges[0]
	want := EdgeSpec{From: "review", Branches: []BranchSpec{
		{Label: "approve", To: END},
		{Label: "reject", To: "draft"},
	}}
	if !reflect.DeepEqual(edge, want) {
		t.Errorf("edge = %+v, want %+v", edge, want)
	}
}

func TestRenderSVG_DrawsLabeledBranches(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	if err := buildReviewLoop(t).Inspect().RenderSVG(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	// Two static edges (START->draft, draft->review) + two dashed branches.
	if got := strings.Count(out, "marker-end="); got != 4 {
		t.Errorf("edge count = %d, want 4", got)
	}
	if got := strings.Count(out, `marker-end="url(#ad)" stroke-dasharray="4 3"`); got != 2 {
		t.Errorf("dashed branch edges = %d, want 2", got)
	}
	for _, label := range []string{">approve</text>", ">reject</text>"} {
		if !strings.Contains(out, label) {
			t.Errorf("SVG missing branch label %q", label)
		}
	}
	if strings.Contains(out, "router?") {
		t.Error("branch-map edges must not be drawn as an unlabeled router stub")
	}
}

func TestRenderSVGAnnotated_LinksAndTooltips(t *testing.T) {
	t.Parallel()
	spec := buildReviewLoop(t).Inspect()
	var buf bytes.Buffer
	err := spec.RenderSVGAnnotated(&buf, map[string]NodeAnnotation{
		"draft":  {Href: `/steps?id=1&kind="draft"`, Tooltip: `took <2s> & "ok"`},
		"review": {Tooltip: "tooltip only"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		`<a href="/steps?id=1&amp;kind=&quot;draft&quot;">`,
		`<title>took &lt;2s&gt; &amp; &quot;ok&quot;</title>`,
		`<title>tooltip only</title>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("SVG missing %q", want)
		}
	}
	// Only the node with an Href is wrapped in a link.
	if got := strings.Count(out, "<a "); got != 1 {
		t.Errorf("links = %d, want 1", got)
	}
	if got := strings.Count(out, "</a>"); got != 1 {
		t.Errorf("closing links = %d, want 1", got)
	}

	var plain bytes.Buffer
	if err := spec.RenderSVG(&plain); err != nil {
		t.Fatal(err)
	}
	var nilAnn bytes.Buffer
	if err := spec.RenderSVGAnnotated(&nilAnn, nil); err != nil {
		t.Fatal(err)
	}
	if plain.String() != nilAnn.String() {
		t.Error("RenderSVGAnnotated(nil) differs from RenderSVG")
	}
}

// TestRenderSVG_SkipsDanglingReferences covers hand-built Specs whose
// edges name nodes that are not in the spec: those edges are skipped
// instead of being drawn to the origin.
func TestRenderSVG_SkipsDanglingReferences(t *testing.T) {
	t.Parallel()
	spec := Spec{
		Entry: "a",
		Nodes: []NodeSpec{{Name: "a"}},
		StaticEdges: []EdgeSpec{
			{From: START, To: "a"},
			{From: "a", To: "ghost"},
		},
		ConditionalEdges: []EdgeSpec{{From: "phantom"}},
	}
	var buf bytes.Buffer
	if err := spec.RenderSVG(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if got := strings.Count(out, "marker-end="); got != 1 {
		t.Errorf("edges drawn = %d, want only START->a", got)
	}
	if strings.Contains(out, "router?") || strings.Contains(out, "ghost") || strings.Contains(out, "phantom") {
		t.Errorf("dangling reference was rendered:\n%s", out)
	}
}

var errWrite = errors.New("write failed")

// failingWriter fails the first write whose payload contains failOn.
type failingWriter struct {
	failOn string
	buf    bytes.Buffer
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.failOn) {
		return 0, errWrite
	}
	return w.buf.Write(p)
}

func TestRenderSVG_PropagatesWriterErrors(t *testing.T) {
	t.Parallel()
	spec := buildReviewLoop(t).Inspect()
	for _, failOn := range []string{"<svg ", "<defs>", "</svg>"} {
		t.Run(failOn, func(t *testing.T) {
			t.Parallel()
			w := &failingWriter{failOn: failOn}
			if err := spec.RenderSVG(w); !errors.Is(err, errWrite) {
				t.Fatalf("err = %v, want the writer error", err)
			}
		})
	}
}

func TestEscapeSVG(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"":             "",
		"plain":        "plain",
		`<a href="x">`: `&lt;a href=&quot;x&quot;&gt;`,
		"fish & chips": "fish &amp; chips",
		"&amp;":        "&amp;amp;",
		"ünïcødé <ok>": "ünïcødé &lt;ok&gt;",
	}
	for in, want := range cases {
		if got := escapeSVG(in); got != want {
			t.Errorf("escapeSVG(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrettyName(t *testing.T) {
	t.Parallel()
	cases := map[string]string{START: "START", END: "END", "tools": "tools", "": ""}
	for in, want := range cases {
		if got := prettyName(in); got != want {
			t.Errorf("prettyName(%q) = %q, want %q", in, got, want)
		}
	}
}
