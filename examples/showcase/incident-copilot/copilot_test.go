package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/examples/showcase/internal/kit"
	"github.com/YasserCR/galdor/pkg/agui"
	"github.com/YasserCR/galdor/pkg/eval"
)

// TestEvalFromReplay runs the eval set against the model calls recorded
// in the fixture: no model is called, and every case must pass.
func TestEvalFromReplay(t *testing.T) {
	prov, err := kit.Replay(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Calls []struct {
			Model string `json:"model"`
		} `json:"calls"`
	}
	if jerr := json.Unmarshal(rec, &meta); jerr != nil || len(meta.Calls) == 0 {
		t.Fatalf("fixture: %v", jerr)
	}

	ds := eval.MustLoadDataset(datasetPath)
	report, err := eval.Run(context.Background(), evalConfig(prov, meta.Calls[0].Model, ds))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range report.Cases {
		if !c.Pass {
			t.Errorf("%s failed: err=%q scores=%+v", c.Case.ID, c.Err, c.Scores)
		}
	}
}

// TestAGUIApproval drives the AG-UI endpoint the way a front end does:
// the first run stops at an interrupt for the rollback, and the second
// run resumes it with the person's approval.
func TestAGUIApproval(t *testing.T) {
	ctx := context.Background()
	sc, _ := scenarioByID("bad-deploy")
	cop, err := NewCopilot(ctx, Options{Provider: scripted, Model: kit.ScriptedModel, Scenario: sc})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cop.Close() }()
	h, err := agui.NewHandler(agui.Config{Agent: cop.Agent, System: []string{systemPrompt}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	alert, _ := json.Marshal(sc.Alert)
	thread := &frontEnd{messages: []agui.Message{{ID: "u1", Role: "user", Content: alert}}}

	finished := thread.run(t, srv.URL, "run-1", nil)
	if finished.Outcome == nil || finished.Outcome.Type != "interrupt" || len(finished.Outcome.Interrupts) != 1 {
		t.Fatalf("first run should stop at one interrupt, got %+v", finished.Outcome)
	}
	in := finished.Outcome.Interrupts[0]
	call := thread.call(in.ToolCallID)
	if call.Function.Name != "rollback_deploy" || !strings.Contains(call.Function.Arguments, "v2.30.4") {
		t.Fatalf("interrupt is for %s %s", call.Function.Name, call.Function.Arguments)
	}
	if got := cop.Platform.Actions(); len(got) != 0 {
		t.Fatalf("nothing should run before approval, ran %v", got)
	}

	finished = thread.run(t, srv.URL, "run-2", []agui.ResumeEntry{{
		InterruptID: in.ID,
		Status:      "resolved",
		Payload:     json.RawMessage(`{"approved":true}`),
	}})
	if finished.Outcome != nil && finished.Outcome.Type != "success" {
		t.Fatalf("second run should succeed, got %+v", finished.Outcome)
	}
	if got := cop.Platform.Actions(); !slices.Equal(got, []string{"rollback_deploy checkout-api v2.30.4"}) {
		t.Fatalf("actions = %v", got)
	}
	last := thread.messages[len(thread.messages)-1]
	if last.Role != "assistant" || !strings.Contains(string(last.Content), "Recovered") {
		t.Fatalf("last message = %s %s", last.Role, last.Content)
	}
}

// frontEnd keeps a thread's messages from the events of each run, as an
// AG-UI client does.
type frontEnd struct {
	messages []agui.Message
}

func (f *frontEnd) call(id string) agui.ToolCall {
	for _, m := range f.messages {
		for _, c := range m.ToolCalls {
			if c.ID == id {
				return c
			}
		}
	}
	return agui.ToolCall{}
}

func (f *frontEnd) run(t *testing.T, url, runID string, resume []agui.ResumeEntry) agui.Event {
	t.Helper()
	body, err := json.Marshal(agui.RunAgentInput{ThreadID: "t1", RunID: runID, Messages: f.messages, Resume: resume})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	byID := map[string]int{}
	text := map[string]*strings.Builder{}
	args := map[string]*strings.Builder{}
	var finished agui.Event
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var e agui.Event
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			t.Fatal(err)
		}
		switch e.Type {
		case agui.EventTextMessageStart:
			byID[e.MessageID] = len(f.messages)
			text[e.MessageID] = &strings.Builder{}
			f.messages = append(f.messages, agui.Message{ID: e.MessageID, Role: "assistant"})
		case agui.EventTextMessageContent:
			text[e.MessageID].WriteString(*e.Delta)
		case agui.EventToolCallStart:
			i, ok := byID[e.ParentMessageID]
			if !ok {
				i = len(f.messages)
				byID[e.ParentMessageID] = i
				f.messages = append(f.messages, agui.Message{ID: e.ParentMessageID, Role: "assistant"})
			}
			args[e.ToolCallID] = &strings.Builder{}
			f.messages[i].ToolCalls = append(f.messages[i].ToolCalls, agui.ToolCall{
				ID: e.ToolCallID, Type: "function", Function: agui.FunctionCall{Name: e.ToolCallName},
			})
		case agui.EventToolCallArgs:
			args[e.ToolCallID].WriteString(*e.Delta)
		case agui.EventToolCallResult:
			content, _ := json.Marshal(*e.Content)
			f.messages = append(f.messages, agui.Message{ID: e.MessageID, Role: "tool", ToolCallID: e.ToolCallID, Content: content})
		case agui.EventRunFinished, agui.EventRunError:
			finished = e
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if finished.Type != agui.EventRunFinished {
		t.Fatalf("run ended with %s: %s", finished.Type, finished.Message)
	}
	for id, b := range text {
		content, _ := json.Marshal(b.String())
		f.messages[byID[id]].Content = content
	}
	for i := range f.messages {
		for j, c := range f.messages[i].ToolCalls {
			if b, ok := args[c.ID]; ok {
				f.messages[i].ToolCalls[j].Function.Arguments = b.String()
			}
		}
	}
	return finished
}

// TestPageTeamKnowsOnlyTheScenarioTeams checks that paging a team no
// service belongs to fails with the teams there are, so a model that
// guesses a name can correct it, and that the failed page is not
// counted as an action that ran.
func TestPageTeamKnowsOnlyTheScenarioTeams(t *testing.T) {
	sc, ok := scenarioByID("payments-outage")
	if !ok {
		t.Fatal("no payments-outage scenario")
	}
	p := NewPlatform(sc)
	reg, err := p.Tools()
	if err != nil {
		t.Fatal(err)
	}
	page, ok := reg.Get("page_team")
	if !ok {
		t.Fatal("no page_team tool")
	}
	ctx := context.Background()

	_, err = page.ExecuteJSON(ctx, json.RawMessage(`{"team":"payments-gateway","summary":"503s"}`))
	if err == nil || !strings.Contains(err.Error(), "checkout, payments") {
		t.Fatalf("paging an unknown team: err = %v, want the scenario's teams listed", err)
	}
	if got := p.Actions(); len(got) != 0 {
		t.Fatalf("a failed page was recorded: %v", got)
	}

	if _, err := page.ExecuteJSON(ctx, json.RawMessage(`{"team":"payments","summary":"503s"}`)); err != nil {
		t.Fatalf("paging the payments team: %v", err)
	}
	if got := p.Actions(); !slices.Equal(got, []string{"page_team payments"}) {
		t.Fatalf("actions = %v, want [page_team payments]", got)
	}
}

// TestCheckEvalFlags checks that -eval and -record refuse the flags they
// would otherwise ignore.
func TestCheckEvalFlags(t *testing.T) {
	for _, c := range []struct {
		set  []string
		want string
	}{
		{[]string{"eval"}, ""},
		{[]string{"record", "eval"}, ""},
		{[]string{"eval", "traces"}, "-traces does not apply"},
		{[]string{"incident", "record", "yes"}, "-incident, -yes do not apply"},
	} {
		err := checkEvalFlags(c.set)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%v: unexpected error %v", c.set, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%v: err = %v, want it to contain %q", c.set, err, c.want)
		}
	}
}
