package compact_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/compact"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/testprovider"
)

func call(id, name, args string) schema.Message {
	m := schema.AssistantMessage("")
	m.Content = nil
	m.ToolCalls = []schema.ToolCall{{ID: id, Name: name, Arguments: json.RawMessage(args)}}
	return m
}

func conversation() []schema.Message {
	return []schema.Message{
		schema.SystemMessage("be useful"),
		schema.UserMessage("find the invoice for ACME " + strings.Repeat("x", 400)),
		call("c1", "activate_skill", `{"name":"billing"}`),
		schema.ToolResultMessage("c1", `"<skill_content name=\"billing\">Always quote the invoice id.</skill_content>"`),
		call("c2", "search", `{"q":"ACME"}`),
		schema.ToolResultMessage("c2", `"INV-42 "`+strings.Repeat("y", 400)),
		schema.AssistantMessage("Found INV-42."),
		schema.UserMessage("now email it"),
		call("c3", "email", `{"to":"acme"}`),
		schema.ToolResultMessage("c3", `"sent"`),
	}
}

func roles(msgs []schema.Message) string {
	r := make([]string, 0, len(msgs))
	for _, m := range msgs {
		r = append(r, string(m.Role))
	}
	return strings.Join(r, ",")
}

func TestWindow(t *testing.T) {
	msgs := conversation()
	out, err := compact.Window(3).Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	// The last three are user, assistant(call), tool: no cut inside the pair.
	if got := roles(out); got != "system,user,assistant,tool" {
		t.Fatalf("roles: %s", got)
	}
	// A cut that would land on a tool result moves back to its call.
	out, _ = compact.Window(1).Compact(context.Background(), msgs)
	if got := roles(out); got != "system,assistant,tool" {
		t.Fatalf("roles with n=1: %s", got)
	}
	if same, _ := compact.Window(0).Compact(context.Background(), msgs); len(same) != len(msgs) {
		t.Fatal("n=0 keeps everything")
	}
	if len(msgs) != 10 || msgs[1].Role != schema.RoleUser {
		t.Fatal("input modified")
	}
}

func TestSummarize(t *testing.T) {
	p := testprovider.New(testprovider.Responses("User wants ACME's invoice; it is INV-42."))
	var used schema.Usage
	c, err := compact.Summarize(compact.SummarizeConfig{
		Provider: p, Model: "small", Threshold: 50, KeepRecent: 3,
		KeepTools: []string{"activate_skill"},
		OnUsage:   func(u schema.Usage) { used = u },
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := conversation()
	out, err := c.Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	// Kept tail starts with a user message, so the summary joins it.
	if got := roles(out); got != "system,user,assistant,tool" {
		t.Fatalf("roles: %s", got)
	}
	first := out[1].Text()
	for _, want := range []string{compact.SummaryPrefix, "INV-42", "Always quote the invoice id.", "now email it"} {
		if !strings.Contains(first, want) {
			t.Errorf("summary message missing %q:\n%s", want, first)
		}
	}
	if used.OutputTokens == 0 {
		t.Error("OnUsage not called")
	}
	req := p.Requests()[0]
	if req.Model != "small" || !strings.Contains(req.Messages[1].Text(), "[assistant calls tool search (c2)]") {
		t.Fatalf("summarizer request: %+v", req.Messages[1].Text())
	}
	if strings.Contains(req.Messages[1].Text(), "now email it") {
		t.Error("kept messages must not be summarized")
	}
	if msgs[7].Text() != "now email it" {
		t.Fatal("input modified")
	}
}

func TestSummarize_TailStartsWithAssistant(t *testing.T) {
	p := testprovider.New(testprovider.Responses("summary"))
	c, _ := compact.Summarize(compact.SummarizeConfig{Provider: p, Model: "m", Threshold: 10, KeepRecent: 4})
	msgs := conversation()[:7] // ends with the assistant's text answer
	out, err := c.Compact(context.Background(), msgs)
	if err != nil {
		t.Fatal(err)
	}
	if got := roles(out); got != "system,user,assistant,tool,assistant,tool,assistant" {
		t.Fatalf("roles: %s", got)
	}
	if !strings.HasPrefix(out[1].Text(), compact.SummaryPrefix) {
		t.Fatalf("summary message: %q", out[1].Text())
	}
}

func TestSummarize_BelowThresholdAndErrors(t *testing.T) {
	p := testprovider.New()
	c, _ := compact.Summarize(compact.SummarizeConfig{Provider: p, Model: "m", Threshold: 1 << 20})
	msgs := conversation()
	if out, err := c.Compact(context.Background(), msgs); err != nil || len(out) != len(msgs) {
		t.Fatalf("below threshold: %v %d", err, len(out))
	}
	if len(p.Requests()) != 0 {
		t.Fatal("no model call below the threshold")
	}

	boom := errors.New("boom")
	c, _ = compact.Summarize(compact.SummarizeConfig{Provider: testprovider.New(testprovider.Errors(boom)), Model: "m", Threshold: 1})
	if _, err := c.Compact(context.Background(), msgs); !errors.Is(err, boom) {
		t.Fatalf("provider error: %v", err)
	}
	c, _ = compact.Summarize(compact.SummarizeConfig{Provider: testprovider.New(testprovider.Responses("  ")), Model: "m", Threshold: 1})
	if _, err := c.Compact(context.Background(), msgs); err == nil {
		t.Fatal("empty summary must fail")
	}
	for _, cfg := range []compact.SummarizeConfig{{Model: "m", Threshold: 1}, {Provider: p, Threshold: 1}, {Provider: p, Model: "m"}} {
		if _, err := compact.Summarize(cfg); err == nil {
			t.Errorf("config %+v must fail", cfg)
		}
	}
	var _ provider.Provider = p
}

func TestEstimate(t *testing.T) {
	msgs := []schema.Message{schema.UserMessage(strings.Repeat("a", 400))}
	if n := compact.Estimate(msgs); n < 100 || n > 110 {
		t.Fatalf("estimate: %d", n)
	}
	img := schema.Message{Role: schema.RoleUser, Content: []schema.ContentPart{schema.ImagePartURL("https://x/y.png")}}
	if n := compact.Estimate([]schema.Message{img}); n < 1000 {
		t.Fatalf("image estimate: %d", n)
	}
}
