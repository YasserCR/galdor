package agui_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/agui"
	"github.com/YasserCR/galdor/pkg/graph"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// errProvider fails every call with err.
type errProvider struct{ err error }

func (errProvider) Name() string { return "err" }
func (errProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true}
}
func (p errProvider) Generate(context.Context, provider.Request) (*provider.Response, error) {
	return nil, p.err
}
func (p errProvider) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return nil, p.err
}

// ctxProvider fails with the context's error, as a provider does when
// the caller goes away mid-request.
type ctxProvider struct{}

func (ctxProvider) Name() string                        { return "ctx" }
func (ctxProvider) Capabilities() provider.Capabilities { return provider.Capabilities{} }
func (ctxProvider) Generate(ctx context.Context, _ provider.Request) (*provider.Response, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (ctxProvider) Stream(ctx context.Context, _ provider.Request) (provider.StreamReader, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// eventsProvider streams one fixed list of raw provider events.
type eventsProvider struct{ evs []provider.Event }

func (*eventsProvider) Name() string { return "events" }
func (*eventsProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true, Streaming: true}
}
func (*eventsProvider) Generate(context.Context, provider.Request) (*provider.Response, error) {
	return nil, errors.New("generate not scripted")
}
func (p *eventsProvider) Stream(context.Context, provider.Request) (provider.StreamReader, error) {
	return &sliceStream{evs: append([]provider.Event(nil), p.evs...)}, nil
}

func TestNewHandler_RejectsBadAgentConfig(t *testing.T) {
	_, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: &fakeProvider{}, Model: "m", MaxIterations: -1}})
	if err == nil || !strings.Contains(err.Error(), "MaxIterations") {
		t.Fatalf("err = %v, want a MaxIterations error", err)
	}
}

// A client tool that clashes with a server tool makes the per-run agent
// invalid; the run has started, so the failure arrives as RUN_ERROR.
func TestHandler_ClientToolClashFailsTheRun(t *testing.T) {
	p := &fakeProvider{turns: []turn{{text: "unused"}}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t)}, ExposeErrors: true})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"threadId":"t","runId":"r","messages":[{"id":"1","role":"user","content":"hi"}],
		"tools":[{"name":"weather","description":"client weather"}]}`
	evs := run(t, h, body)
	last := evs[len(evs)-1]
	if got := types(evs); got != "RUN_STARTED RUN_ERROR" {
		t.Fatalf("events %s", got)
	}
	if msg, _ := last["message"].(string); !strings.Contains(msg, "weather") || last["code"] != "agent_error" {
		t.Fatalf("RUN_ERROR %v", last)
	}
	if len(p.reqs) != 0 {
		t.Fatalf("the model must not be called: %d calls", len(p.reqs))
	}
}

func TestHandler_ErrorCodes(t *testing.T) {
	for _, c := range []struct {
		err  error
		code string
	}{
		{fmt.Errorf("upstream: %w", context.DeadlineExceeded), "timeout"},
		{fmt.Errorf("wrapped: %w", agent.ErrApprovalPending), "approval_pending"},
		{fmt.Errorf("wrapped: %w", graph.ErrMaxSteps), "max_steps"},
		{errors.New("boom"), "agent_error"},
	} {
		t.Run(c.code, func(t *testing.T) {
			h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: errProvider{c.err}, Model: "m"}})
			if err != nil {
				t.Fatal(err)
			}
			evs := run(t, h, userHello)
			last := evs[len(evs)-1]
			if last["type"] != agui.EventRunError || last["code"] != c.code {
				t.Fatalf("got %v, want code %s", last, c.code)
			}
		})
	}
}

func TestHandler_LogsFailedRuns(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: errProvider{errors.New("secret detail")}, Model: "m"}, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	evs := run(t, h, userHello)
	if msg := evs[len(evs)-1]["message"]; msg != "the agent run failed" {
		t.Fatalf("client message %v must stay generic", msg)
	}
	if log := buf.String(); !strings.Contains(log, "agui: run failed") || !strings.Contains(log, "secret detail") {
		t.Fatalf("log %q", log)
	}
}

// When the client is gone the run ends without RUN_ERROR or
// RUN_FINISHED: nobody is reading the stream.
func TestHandler_ClientGoneWritesNoError(t *testing.T) {
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: ctxProvider{}, Model: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(userHello)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, agui.EventRunStarted) {
		t.Fatalf("body %q", body)
	}
	if strings.Contains(body, agui.EventRunError) || strings.Contains(body, agui.EventRunFinished) {
		t.Fatalf("a gone client must get no terminal event: %q", body)
	}
}

// A run stopped by the iteration cap can leave server calls unanswered;
// they are not reported as calls for the client to run.
func TestHandler_IterationCapLeavesNoClientCalls(t *testing.T) {
	p := &fakeProvider{turns: []turn{{calls: []schema.ToolCall{call("c1", "weather", `{"city":"Lima"}`)}}}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t), MaxIterations: 1}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"threadId":"t","runId":"r","messages":[{"id":"1","role":"user","content":"hi"}],
		"tools":[{"name":"pick_color","description":"client tool"}]}`
	evs := run(t, h, body)
	last := evs[len(evs)-1]
	if last["type"] != agui.EventRunFinished {
		t.Fatalf("last event %v", last)
	}
	if _, has := last["outcome"]; has {
		t.Fatalf("server call reported as pending for the client: %v", last["outcome"])
	}
	if strings.Contains(types(evs), agui.EventToolCallResult) {
		t.Fatal("the capped call must not run")
	}
}

func interruptIDs(t *testing.T, evs []map[string]any) []string {
	t.Helper()
	out, _ := evs[len(evs)-1]["outcome"].(map[string]any)
	if out["type"] != "interrupt" {
		t.Fatalf("outcome %v, want interrupt", out)
	}
	list, _ := out["interrupts"].([]any)
	ids := make([]string, 0, len(list))
	for _, in := range list {
		ids = append(ids, in.(map[string]any)["id"].(string))
	}
	return ids
}

// Only calls that need approval become interrupts.
func TestHandler_InterruptsOnlyCallsThatNeedApproval(t *testing.T) {
	p := &fakeProvider{turns: []turn{{calls: []schema.ToolCall{
		call("c1", "weather", `{"city":"Quito"}`),
		call("c2", "weather", `{"city":"Lima"}`),
	}}}}
	needs := func(c schema.ToolCall) bool { return strings.Contains(string(c.Arguments), "Quito") }
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t), NeedsApproval: needs}})
	if err != nil {
		t.Fatal(err)
	}
	evs := run(t, h, userHello)
	if ids := interruptIDs(t, evs); len(ids) != 1 || ids[0] != "c1" {
		t.Fatalf("interrupts %v, want [c1]", ids)
	}
}

const twoPendingCalls = `{"id":"m1","role":"user","content":"weather?"},
	{"id":"m2","role":"assistant","toolCalls":[
		{"id":"c1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Quito\"}"}},
		{"id":"c2","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Lima\"}"}}]}`

// A resume that decides only some calls interrupts again for the rest.
func TestHandler_PartialResumeInterruptsForTheRest(t *testing.T) {
	p := &fakeProvider{}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t),
		NeedsApproval: func(schema.ToolCall) bool { return true }}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"threadId":"t","runId":"r","messages":[` + twoPendingCalls + `],
		"resume":[{"interruptId":"c1","status":"resolved"}]}`
	evs := run(t, h, body)
	if ids := interruptIDs(t, evs); len(ids) != 1 || ids[0] != "c2" {
		t.Fatalf("interrupts %v, want [c2]", ids)
	}
}

// Denials, by cancelling or by resolving with approved false, answer
// the call in place with the reason; approved calls run.
func TestHandler_ResumeDenials(t *testing.T) {
	p := &fakeProvider{turns: []turn{{text: "Done."}}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t),
		NeedsApproval: func(schema.ToolCall) bool { return true }}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"threadId":"t","runId":"r","messages":[` + twoPendingCalls + `],
		"resume":[
			{"interruptId":"c1","status":"cancelled","payload":{"reason":"not now"}},
			{"interruptId":"c2","status":"resolved","payload":{"approved":false,"reason":"no"}}]}`
	evs := run(t, h, body)
	results := map[string]string{}
	for _, ev := range evs {
		if ev["type"] == agui.EventToolCallResult {
			results[ev["toolCallId"].(string)] = ev["content"].(string)
		}
	}
	if !strings.Contains(results["c1"], "denied") || !strings.Contains(results["c1"], "not now") {
		t.Fatalf("c1 result %q", results["c1"])
	}
	if !strings.Contains(results["c2"], "denied") || !strings.HasSuffix(results["c2"], ": no") {
		t.Fatalf("c2 result %q", results["c2"])
	}
	if evs[len(evs)-1]["type"] != agui.EventRunFinished {
		t.Fatalf("run did not finish: %s", types(evs))
	}
}

func TestHandler_RejectsInvalidInput(t *testing.T) {
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: &fakeProvider{}, Model: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	for name, c := range map[string]struct {
		messages, resume, want string
	}{
		"resume without id":   {`[]`, `[{"status":"resolved"}]`, "without interruptId"},
		"resume bad payload":  {`[]`, `[{"interruptId":"c1","status":"resolved","payload":"yes"}]`, "resume payload for c1"},
		"system not a string": {`[{"id":"1","role":"system","content":["x"]}]`, `[]`, "system content must be a string"},
		"assistant not text":  {`[{"id":"1","role":"assistant","content":[{"type":"text","text":"x"}]}]`, `[]`, "assistant content must be a string"},
		"tool call no name":   {`[{"id":"1","role":"assistant","toolCalls":[{"id":"c1","function":{"arguments":"{}"}}]}]`, `[]`, "tool call without id or name"},
		"tool bad content":    {`[{"id":"1","role":"tool","toolCallId":"c1","content":42}]`, `[]`, "string or a list of content parts"},
		"image no source":     {`[{"id":"1","role":"user","content":[{"type":"image"}]}]`, `[]`, "image part without a source"},
		"image file source":   {`[{"id":"1","role":"user","content":[{"type":"image","source":{"type":"file","value":"f1"}}]}]`, `[]`, `image source type "file"`},
		"image bad base64":    {`[{"id":"1","role":"user","content":[{"type":"image","source":{"type":"data","value":"%%%"}}]}]`, `[]`, "not valid base64"},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"threadId":"t","runId":"r","messages":` + c.messages + `,"resume":` + c.resume + `}`
			resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), c.want) {
				t.Fatalf("status %d body %q, want 400 with %q", resp.StatusCode, b, c.want)
			}
		})
	}
}

func TestHandler_ConvertsAssistantHistoryAndImages(t *testing.T) {
	p := &fakeProvider{turns: []turn{{text: "ok"}}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t)}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"threadId":"t","runId":"r","messages":[
		{"id":"1","role":"system","content":"sys"},
		{"id":"2","role":"user","content":[{"type":"image","source":{"type":"url","value":"https://example.com/a.png"}}]},
		{"id":"3","role":"assistant","content":"checking","toolCalls":[{"id":"c9","type":"function","function":{"name":"weather","arguments":"not json"}}]},
		{"id":"4","role":"tool","toolCallId":"c9","content":[{"type":"text","text":"sunny"}]},
		{"id":"5","role":"assistant","content":""},
		{"id":"6","role":"user"}]}`
	run(t, h, body)
	msgs := p.reqs[0].Messages
	if len(msgs) != 6 {
		t.Fatalf("messages: %+v", msgs)
	}
	if msgs[0].Role != schema.RoleSystem || msgs[0].Text() != "sys" {
		t.Fatalf("system: %+v", msgs[0])
	}
	if img := msgs[1].Content[0]; img.Type != schema.ContentTypeImage || img.Image.URL != "https://example.com/a.png" {
		t.Fatalf("image url part: %+v", msgs[1].Content)
	}
	a := msgs[2]
	if a.Role != schema.RoleAssistant || a.Text() != "checking" || len(a.ToolCalls) != 1 {
		t.Fatalf("assistant: %+v", a)
	}
	if tc := a.ToolCalls[0]; tc.ID != "c9" || tc.Name != "weather" || string(tc.Arguments) != `{}` {
		t.Fatalf("invalid arguments should become {}: %+v", tc)
	}
	if msgs[3].Role != schema.RoleTool || msgs[3].ToolCallID != "c9" || msgs[3].Text() != "sunny" {
		t.Fatalf("tool result: %+v", msgs[3])
	}
	if msgs[4].Role != schema.RoleAssistant || len(msgs[4].Content) != 0 {
		t.Fatalf("empty assistant text must add no part: %+v", msgs[4])
	}
	if msgs[5].Role != schema.RoleUser || msgs[5].Text() != "" {
		t.Fatalf("user without content: %+v", msgs[5])
	}
}

// Empty text deltas and tool deltas without an id carry nothing and
// produce no events.
func TestHandler_StreamSkipsEmptyDeltas(t *testing.T) {
	p := &eventsProvider{evs: []provider.Event{
		{Type: provider.EventMessageStart},
		{Type: provider.EventContentDelta, ContentDelta: ""},
		{Type: provider.EventToolCallDelta},
		{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{Name: "weather"}},
		{Type: provider.EventContentDelta, ContentDelta: "Hi"},
		{Type: provider.EventMessageStop},
	}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	evs := run(t, h, userHello)
	want := "RUN_STARTED TEXT_MESSAGE_START TEXT_MESSAGE_CONTENT TEXT_MESSAGE_END RUN_FINISHED"
	if got := types(evs); got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
	if evs[2]["delta"] != "Hi" {
		t.Fatalf("delta %v", evs[2]["delta"])
	}
}
