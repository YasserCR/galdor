package compact_test

import (
	"context"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
)

// A tool call followed only by its results cannot be split, so when the
// only possible cut would separate them nothing is dropped.
func TestCompactors_KeepAnUnsplittableTail(t *testing.T) {
	msgs := []schema.Message{
		schema.SystemMessage("sys"),
		call("c1", "search", `{"q":"`+strings.Repeat("z", 400)+`"}`),
		schema.ToolResultMessage("c1", strings.Repeat("r", 400)),
	}

	out, err := compact.Window(1).Compact(context.Background(), msgs)
	if err != nil || len(out) != len(msgs) {
		t.Fatalf("Window: %d messages, %v; want all %d", len(out), err, len(msgs))
	}

	p := testprovider.New(testprovider.Responses("unused"))
	c, err := compact.Summarize(compact.SummarizeConfig{Provider: p, Model: "m", Threshold: 1, KeepRecent: 1})
	if err != nil {
		t.Fatal(err)
	}
	out, err = c.Compact(context.Background(), msgs)
	if err != nil || len(out) != len(msgs) {
		t.Fatalf("Summarize: %d messages, %v; want all %d", len(out), err, len(msgs))
	}
	if n := len(p.Requests()); n != 0 {
		t.Fatalf("Summarize called the model %d times with nothing to summarize", n)
	}
}

// The transcript shows tool arguments as compact JSON, and arguments
// that are not JSON as they are. A keep tool that never returned a
// result adds no kept-results section.
func TestSummarize_TranscriptArgumentsAndKeptResults(t *testing.T) {
	p := testprovider.New(testprovider.Responses("the summary"))
	c, err := compact.Summarize(compact.SummarizeConfig{
		Provider: p, Model: "m", Threshold: 1, KeepRecent: 1,
		KeepTools: []string{"activate_skill"},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []schema.Message{
		schema.UserMessage("look it up"),
		call("c1", "search", `{ "q" : "ACME" }`),
		schema.ToolResultMessage("c1", "found"),
		call("c2", "lookup", `not json`),
		schema.ToolResultMessage("c2", "nothing"),
		schema.UserMessage("thanks"),
	}
	out, err := c.Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	text := p.Requests()[0].Messages[1].Text()
	for _, want := range []string{
		"[assistant calls tool search (c1)]\n{\"q\":\"ACME\"}\n",
		"[assistant calls tool lookup (c2)]\nnot json\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("transcript missing %q:\n%s", want, text)
		}
	}
	if len(out) != 1 || out[0].Role != schema.RoleUser {
		t.Fatalf("roles: %s", roles(out))
	}
	got := out[0].Text()
	if !strings.HasPrefix(got, compact.SummaryPrefix) || !strings.Contains(got, "the summary") || !strings.Contains(got, "thanks") {
		t.Fatalf("summary message %q", got)
	}
	if strings.Contains(got, "Tool results kept") {
		t.Fatalf("kept-results section without kept results: %q", got)
	}
}
