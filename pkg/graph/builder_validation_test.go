package graph

import (
	"errors"
	"strings"
	"testing"
)

// compileProblems compiles g and returns the individual problems of the
// resulting *CompileError, failing the test if Compile succeeded or
// returned anything other than a *CompileError.
func compileProblems(t *testing.T, g *Graph[counter]) []error {
	t.Helper()
	_, err := g.Compile()
	if !errors.Is(err, ErrCompile) {
		t.Fatalf("Compile err = %v, want ErrCompile", err)
	}
	var ce *CompileError
	if !errors.As(err, &ce) {
		t.Fatalf("Compile err = %T, want *CompileError", err)
	}
	return ce.Problems
}

func hasProblem(problems []error, substr string) bool {
	for _, p := range problems {
		if strings.Contains(p.Error(), substr) {
			return true
		}
	}
	return false
}

func toEnd(_ counter) string { return END }

// TestBuilder_MisuseSurfacesAtCompile verifies that every builder misuse
// is recorded (keeping the chain intact) and reported by Compile with a
// message naming the offending call.
func TestBuilder_MisuseSurfacesAtCompile(t *testing.T) {
	t.Parallel()
	// base is a valid START -> x -> END graph each case extends.
	base := func() *Graph[counter] {
		return New[counter]().AddNode("x", noop).AddEdge(START, "x")
	}
	cases := []struct {
		name  string
		build func() *Graph[counter]
		want  string
	}{
		{
			name:  "AddEdge empty from",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddEdge("", "x") },
			want:  "AddEdge: empty endpoint",
		},
		{
			name:  "AddEdge empty to",
			build: func() *Graph[counter] { return base().AddEdge("x", "") },
			want:  "AddEdge: empty endpoint",
		},
		{
			name:  "AddEdge second static edge",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddEdge("x", "x") },
			want:  `"x" already has static edge -> "__end__"`,
		},
		{
			name:  "AddEdge after a router",
			build: func() *Graph[counter] { return base().AddConditionalEdge("x", toEnd).AddEdge("x", END) },
			want:  `AddEdge: "x" already has a conditional edge`,
		},
		{
			name:  "AddConditionalEdge empty from",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddConditionalEdge("", toEnd) },
			want:  "AddConditionalEdge: empty from",
		},
		{
			name:  "AddConditionalEdge on END",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddConditionalEdge(END, toEnd) },
			want:  "AddConditionalEdge: cannot install router on END",
		},
		{
			name:  "AddConditionalEdge nil router",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddConditionalEdge("x", nil) },
			want:  `AddConditionalEdge("x"): router is nil`,
		},
		{
			name: "AddConditionalEdge second router",
			build: func() *Graph[counter] {
				return base().AddConditionalEdge("x", toEnd).AddConditionalEdge("x", toEnd)
			},
			want: `AddConditionalEdge: "x" already has a router`,
		},
		{
			name: "AddConditionalEdges empty from",
			build: func() *Graph[counter] {
				return base().AddEdge("x", END).AddConditionalEdges("", toEnd, map[string]string{"a": END})
			},
			want: "AddConditionalEdges: empty from",
		},
		{
			name: "AddConditionalEdges on END",
			build: func() *Graph[counter] {
				return base().AddEdge("x", END).AddConditionalEdges(END, toEnd, map[string]string{"a": END})
			},
			want: "AddConditionalEdges: cannot install router on END",
		},
		{
			name: "AddConditionalEdges nil router",
			build: func() *Graph[counter] {
				return base().AddEdge("x", END).AddConditionalEdges("x", nil, map[string]string{"a": END})
			},
			want: `AddConditionalEdges("x"): router is nil`,
		},
		{
			name: "branch label with empty target",
			build: func() *Graph[counter] {
				return base().AddConditionalEdges("x", toEnd, map[string]string{"a": ""})
			},
			want: `AddConditionalEdges("x"): label "a" has empty target`,
		},
		{
			name: "router installed on START",
			build: func() *Graph[counter] {
				return New[counter]().AddNode("x", noop).AddEdge("x", END).AddConditionalEdge(START, toEnd)
			},
			want: "START must have a static edge, not a conditional one",
		},
		{
			name:  "static edge from an unregistered node",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddEdge("ghost", END) },
			want:  `edge from unknown node "ghost"`,
		},
		{
			name:  "router from an unregistered node",
			build: func() *Graph[counter] { return base().AddEdge("x", END).AddConditionalEdge("ghost", toEnd) },
			want:  `conditional edge from unknown node "ghost"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := compileProblems(t, tc.build())
			if !hasProblem(problems, tc.want) {
				t.Errorf("problems %v do not mention %q", problems, tc.want)
			}
		})
	}
}

// TestCompile_RouterOnStartIsNotReportedAsMissingEntry checks that a
// router on START yields the specific diagnostic only, not the generic
// "missing entry" one as well.
func TestCompile_RouterOnStartIsNotReportedAsMissingEntry(t *testing.T) {
	t.Parallel()
	problems := compileProblems(t,
		New[counter]().AddNode("x", noop).AddEdge("x", END).AddConditionalEdge(START, toEnd))
	if len(problems) != 1 {
		t.Fatalf("problems = %v, want exactly the START-router problem", problems)
	}
}

// TestCompile_ReportsNodeWithBothEdgeKinds covers Compile's defensive
// check for a node carrying both a static edge and a router. The builder
// refuses to create that state, so it is injected directly.
func TestCompile_ReportsNodeWithBothEdgeKinds(t *testing.T) {
	t.Parallel()
	g := New[counter]().AddNode("x", noop).AddEdge(START, "x").AddEdge("x", END)
	g.conditionalEdges["x"] = toEnd
	problems := compileProblems(t, g)
	if !hasProblem(problems, `node "x" has both static and conditional edges`) {
		t.Errorf("problems = %v, want the both-edges problem", problems)
	}
}
