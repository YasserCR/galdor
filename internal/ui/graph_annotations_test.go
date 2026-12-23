package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/internal/store"
	"github.com/YasserCR/galdor/pkg/graph"
)

const stepsSpecJSON = `{"entry":"model","nodes":[{"name":"model"},{"name":"tools"}],` +
	`"static_edges":[{"from":"__START__","to":"model"},{"from":"model","to":"tools"},{"from":"tools","to":"__END__"}],` +
	`"conditional_edges":[]}`

func TestBuildNodeAnnotations(t *testing.T) {
	t.Parallel()
	spans := []store.Span{
		// Deliberately out of start order: annotations follow execution order.
		{SpanID: "n2", Name: "galdor.graph.node", StartTimeUnixNano: 30, EndTimeUnixNano: 30 + 2_500_000,
			StatusCode: "unset", Attributes: map[string]any{"galdor.node.name": "tools"}},
		{SpanID: "n1", Name: "galdor.graph.node", StartTimeUnixNano: 10, EndTimeUnixNano: 10 + 1_500_000,
			StatusCode: "ok", Attributes: map[string]any{"galdor.node.name": "model"}},
		{SpanID: "n3", Name: "galdor.graph.node", StartTimeUnixNano: 40, EndTimeUnixNano: 40 + 500,
			StatusCode: "error"},
		// A second execution of "model" (a loop): the first one wins.
		{SpanID: "n4", Name: "galdor.graph.node", StartTimeUnixNano: 50, EndTimeUnixNano: 60,
			StatusCode: "error", Attributes: map[string]any{"galdor.node.name": "model"}},
		// Not a node span: ignored.
		{SpanID: "c1", Name: "chat m", StartTimeUnixNano: 11, EndTimeUnixNano: 12,
			Attributes: map[string]any{"galdor.node.name": "chatty"}},
	}
	got := buildNodeAnnotations("run-1", spans)
	want := map[string]graph.NodeAnnotation{
		"model":             {Href: "/runs/run-1/steps#step-1", Tooltip: "model · 1.5ms · ok"},
		"tools":             {Href: "/runs/run-1/steps#step-2", Tooltip: "tools · 2.5ms · ok"},
		"galdor.graph.node": {Href: "/runs/run-1/steps#step-3", Tooltip: "galdor.graph.node · 500ns · error"},
	}
	if len(got) != len(want) {
		t.Fatalf("annotations = %+v, want %+v", got, want)
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("annotation[%q] = %+v, want %+v", name, got[name], w)
		}
	}
}

// The run page's graph links each node to the matching step of the
// time-travel view, and the step numbers agree with that view.
func TestRunPage_GraphNodesLinkToSteps(t *testing.T) {
	t.Parallel()
	s := seedStepsStore(t)
	if err := s.SetGraphSpec(context.Background(), "run-steps", []byte(stepsSpecJSON)); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, loopbackReq(http.MethodGet, "/runs/run-steps", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<a href="/runs/run-steps/steps#step-1">`,
		`<a href="/runs/run-steps/steps#step-2">`,
		`<title>model · 1.00s · ok</title>`,
		`<title>tools · 1.00s · ok</title>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("run page graph missing %q", want)
		}
	}

	spans, err := s.SpansForRun(context.Background(), "run-steps")
	if err != nil {
		t.Fatal(err)
	}
	view := buildStepsView(spans, "run-steps")
	if view.Steps[0].NodeName != "model" || view.Steps[1].NodeName != "tools" {
		t.Errorf("steps view order = %q, %q; want model, tools", view.Steps[0].NodeName, view.Steps[1].NodeName)
	}
}

// A spec that no longer decodes hides the graph panel instead of
// failing the run page.
func TestRunPage_UndecodableSpecHidesGraph(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	if err := s.SetGraphSpec(context.Background(), "run-happy", []byte(`{broken`)); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, loopbackReq(http.MethodGet, "/runs/run-happy", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "graph topology") {
		t.Error("graph panel must be hidden when the stored spec does not decode")
	}
}

func TestGraphPage_SelectedRunWithSpec(t *testing.T) {
	t.Parallel()
	s := seedStepsStore(t)
	if err := s.SetGraphSpec(context.Background(), "run-steps", []byte(stepsSpecJSON)); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(s, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// With no ?run= the latest run is selected by default.
	for _, path := range []string{"/graph", "/graph?run=run-steps"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, loopbackReq(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range []string{
			`<option value="run-steps" selected>`,
			`href="/runs/run-steps"`,
			`<svg`,
			`<a href="/runs/run-steps/steps#step-1">`,
			`&#34;entry&#34;:&#34;model&#34;`, // spec pre-filled (escaped) into the textarea
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: graph page missing %q", path, want)
			}
		}
		if strings.Contains(body, "No execution graph recorded") {
			t.Errorf("%s: placeholder shown although a spec is recorded", path)
		}
	}
}

func TestGraphPage_SelectedRunWithoutSpec(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, loopbackReq(http.MethodGet, "/graph?run=run-happy", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "No execution graph recorded for run <code>run-happy</code>") {
		t.Errorf("expected the no-spec placeholder: %s", body)
	}
	if !strings.Contains(body, `<option value="run-happy" selected>`) || !strings.Contains(body, `<option value="run-bad">`) {
		t.Errorf("run dropdown should list both runs with run-happy selected")
	}
}
