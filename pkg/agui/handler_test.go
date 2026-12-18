package agui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/YasserCR/galdor/pkg/agent"
	"github.com/YasserCR/galdor/pkg/agui"
	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
	"github.com/YasserCR/galdor/pkg/tool"
)

// turn is one scripted model reply: text and tool calls, or a paused
// turn the provider continues on the next call.
type turn struct {
	text   string
	calls  []schema.ToolCall
	paused bool
}

func (t turn) stop() schema.StopReason {
	if t.paused {
		return schema.StopReasonPauseTurn
	}
	return ""
}

// fakeProvider replays scripted turns, streaming them when stream is set.
type fakeProvider struct {
	mu     sync.Mutex
	turns  []turn
	stream bool
	reqs   []provider.Request
}

func (*fakeProvider) Name() string { return "fake" }
func (p *fakeProvider) Capabilities() provider.Capabilities {
	return provider.Capabilities{ToolCalling: true, Streaming: p.stream, ProviderTools: true}
}

func (p *fakeProvider) next(req provider.Request) (turn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reqs = append(p.reqs, req)
	if len(p.turns) == 0 {
		return turn{}, errors.New("script exhausted")
	}
	t := p.turns[0]
	p.turns = p.turns[1:]
	return t, nil
}

func (p *fakeProvider) Generate(_ context.Context, req provider.Request) (*provider.Response, error) {
	t, err := p.next(req)
	if err != nil {
		return nil, err
	}
	msg := schema.Message{Role: schema.RoleAssistant, ToolCalls: t.calls}
	if t.text != "" {
		msg.Content = []schema.ContentPart{schema.ThinkingPart("pondering"), schema.TextPart(t.text)}
	}
	return &provider.Response{Message: msg, StopReason: t.stop(), Usage: schema.Usage{InputTokens: 7, OutputTokens: 3}}, nil
}

func (p *fakeProvider) Stream(_ context.Context, req provider.Request) (provider.StreamReader, error) {
	t, err := p.next(req)
	if err != nil {
		return nil, err
	}
	evs := []provider.Event{{Type: provider.EventMessageStart}}
	for _, w := range strings.SplitAfter(t.text, " ") {
		if w != "" {
			evs = append(evs, provider.Event{Type: provider.EventContentDelta, ContentDelta: w})
		}
	}
	for _, c := range t.calls {
		a := string(c.Arguments)
		evs = append(evs,
			provider.Event{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: c.ID, Name: c.Name, ArgumentsDelta: a[:len(a)/2]}},
			provider.Event{Type: provider.EventToolCallDelta, ToolCallDelta: &provider.ToolCallDelta{ID: c.ID, ArgumentsDelta: a[len(a)/2:]}})
	}
	evs = append(evs, provider.Event{Type: provider.EventMessageStop, StopReason: t.stop(), Usage: schema.Usage{InputTokens: 7, OutputTokens: 3}})
	return &sliceStream{evs: evs}, nil
}

type sliceStream struct{ evs []provider.Event }

func (s *sliceStream) Recv(context.Context) (provider.Event, error) {
	if len(s.evs) == 0 {
		return provider.Event{}, io.EOF
	}
	ev := s.evs[0]
	s.evs = s.evs[1:]
	return ev, nil
}
func (*sliceStream) Close() error { return nil }

func weatherTools(t *testing.T) *tool.Registry {
	t.Helper()
	type in struct {
		City string `json:"city"`
	}
	weather := tool.MustNewTool("weather", "Weather for a city", func(ctx context.Context, i in) (string, error) {
		if input, ok := agui.InputFromContext(ctx); ok && len(input.State) > 0 {
			return "sunny in " + i.City + " (state " + string(input.State) + ")", nil
		}
		return "sunny in " + i.City, nil
	})
	reg, err := tool.NewRegistry(weather)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func call(id, name, args string) schema.ToolCall {
	return schema.ToolCall{ID: id, Name: name, Arguments: json.RawMessage(args)}
}

// run posts body and returns the decoded events.
func run(t *testing.T, h http.Handler, body string) []map[string]any {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Post(srv.URL, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d %s: %s", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
	var evs []map[string]any
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			t.Fatalf("unexpected SSE line %q", line)
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatalf("event %q: %v", data, err)
		}
		evs = append(evs, ev)
	}
	verify(t, evs)
	return evs
}

// verify applies the protocol's ordering rules.
func verify(t *testing.T, evs []map[string]any) {
	t.Helper()
	if len(evs) == 0 || evs[0]["type"] != agui.EventRunStarted {
		t.Fatalf("stream must open with RUN_STARTED: %v", evs)
	}
	open := map[string]bool{}
	ended := false
	for i, ev := range evs {
		typ, _ := ev["type"].(string)
		if ended {
			t.Fatalf("event %d (%s) after the run ended", i, typ)
		}
		if _, ok := ev["timestamp"].(float64); !ok {
			t.Errorf("event %d has no timestamp", i)
		}
		for k, v := range ev {
			if v == nil {
				t.Errorf("event %d sends null for %s", i, k)
			}
		}
		key := func(field string) string { s, _ := ev[field].(string); return field + ":" + s }
		switch typ {
		case agui.EventTextMessageStart, agui.EventReasoningMsgStart:
			if open[key("messageId")] {
				t.Fatalf("event %d reopens %s", i, key("messageId"))
			}
			open[key("messageId")] = true
		case agui.EventTextMessageContent, agui.EventReasoningMsgDelta:
			if !open[key("messageId")] {
				t.Fatalf("event %d: content for closed %s", i, key("messageId"))
			}
			if d, _ := ev["delta"].(string); d == "" {
				t.Errorf("event %d: empty delta", i)
			}
		case agui.EventTextMessageEnd, agui.EventReasoningMsgEnd:
			if !open[key("messageId")] {
				t.Fatalf("event %d: end for closed %s", i, key("messageId"))
			}
			delete(open, key("messageId"))
		case agui.EventToolCallStart:
			if ev["toolCallName"] == "" || open[key("toolCallId")] {
				t.Fatalf("event %d: bad tool call start %v", i, ev)
			}
			open[key("toolCallId")] = true
		case agui.EventToolCallArgs:
			if !open[key("toolCallId")] {
				t.Fatalf("event %d: args for closed tool call", i)
			}
		case agui.EventToolCallEnd:
			if !open[key("toolCallId")] {
				t.Fatalf("event %d: end for closed tool call", i)
			}
			delete(open, key("toolCallId"))
		case agui.EventRunFinished:
			if len(open) > 0 {
				t.Fatalf("RUN_FINISHED with open items %v", open)
			}
			if ev["runId"] != evs[0]["runId"] || ev["threadId"] != evs[0]["threadId"] {
				t.Fatal("RUN_FINISHED ids differ from RUN_STARTED")
			}
			ended = true
		case agui.EventRunError:
			ended = true
		}
	}
	if !ended {
		t.Fatal("stream did not end with RUN_FINISHED or RUN_ERROR")
	}
}

func types(evs []map[string]any) string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, ev["type"].(string))
	}
	return strings.Join(out, " ")
}

const userHello = `{"threadId":"t1","runId":"r1","state":{"unit":"C"},"messages":[{"id":"m1","role":"user","content":"weather in Lima?"}]}`

func TestHandler_BackendToolStreaming(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := map[bool]string{true: "streaming", false: "generate"}[stream]
		t.Run(name, func(t *testing.T) {
			p := &fakeProvider{stream: stream, turns: []turn{
				{text: "Let me check.", calls: []schema.ToolCall{call("c1", "weather", `{"city":"Lima"}`)}},
				{text: "It is sunny in Lima."},
			}}
			h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t)}, System: []string{"be brief"}})
			if err != nil {
				t.Fatal(err)
			}
			evs := run(t, h, userHello)
			got := types(evs)
			for _, want := range []string{"RUN_STARTED", "TOOL_CALL_START", "TOOL_CALL_ARGS", "TOOL_CALL_END", "TOOL_CALL_RESULT", "RUN_FINISHED"} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %s in %s", want, got)
				}
			}
			var text, args, result string
			for _, ev := range evs {
				switch ev["type"] {
				case agui.EventTextMessageContent:
					text += ev["delta"].(string)
				case agui.EventToolCallArgs:
					args += ev["delta"].(string)
				case agui.EventToolCallResult:
					result = ev["content"].(string)
				}
			}
			if text != "Let me check.It is sunny in Lima." || args != `{"city":"Lima"}` {
				t.Fatalf("text %q args %q", text, args)
			}
			if !strings.Contains(result, `sunny in Lima (state {\"unit\":\"C\"})`) {
				t.Fatalf("tool result %q", result)
			}
			last := evs[len(evs)-1]
			if _, has := last["outcome"]; has {
				t.Fatalf("a plain success needs no outcome: %v", last)
			}
			usage := last["usage"].([]any)[0].(map[string]any)
			if usage["totalTokens"].(float64) != 20 {
				t.Fatalf("usage %v", usage)
			}
			if !stream && !strings.Contains(got, "REASONING_MESSAGE_CONTENT") {
				t.Fatalf("reasoning not sent: %s", got)
			}
			first := p.reqs[0]
			if first.Messages[0].Text() != "be brief" || first.Messages[1].Text() != "weather in Lima?" {
				t.Fatalf("conversation: %+v", first.Messages)
			}
		})
	}
}

func TestHandler_FrontendToolThenResult(t *testing.T) {
	p := &fakeProvider{stream: true, turns: []turn{
		{calls: []schema.ToolCall{call("f1", "pick_color", `{"options":["red","blue"]}`)}},
		{text: "You chose blue."},
	}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t)}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"threadId":"t1","runId":"r1","messages":[{"id":"m1","role":"user","content":"pick"}],
		"tools":[{"name":"pick_color","description":"Ask the user to pick","parameters":{"type":"object","properties":{"options":{"type":"array"}}}}]}`
	evs := run(t, h, body)
	last := evs[len(evs)-1]
	out, _ := last["outcome"].(map[string]any)
	if out["type"] != "success" || out["pendingToolCallIds"].([]any)[0] != "f1" {
		t.Fatalf("outcome %v", last)
	}
	if strings.Contains(types(evs), "TOOL_CALL_RESULT") {
		t.Fatal("a frontend tool must not get a server result")
	}
	if len(p.reqs[0].Tools) != 2 {
		t.Fatalf("model should see weather and pick_color: %+v", p.reqs[0].Tools)
	}

	// The next run brings the client's tool result.
	body = `{"threadId":"t1","runId":"r2","messages":[
		{"id":"m1","role":"user","content":"pick"},
		{"id":"m2","role":"assistant","toolCalls":[{"id":"f1","type":"function","function":{"name":"pick_color","arguments":"{\"options\":[\"red\",\"blue\"]}"}}]},
		{"id":"m3","role":"tool","toolCallId":"f1","content":"blue"}],
		"tools":[{"name":"pick_color","description":"Ask the user to pick"}]}`
	evs = run(t, h, body)
	if _, has := evs[len(evs)-1]["outcome"]; has || !strings.Contains(types(evs), "TEXT_MESSAGE_CONTENT") {
		t.Fatalf("second run: %s", types(evs))
	}
	if got := p.reqs[1].Messages[2]; got.Role != schema.RoleTool || got.Text() != "blue" {
		t.Fatalf("tool result not passed on: %+v", got)
	}
}

func TestHandler_ApprovalInterruptAndResume(t *testing.T) {
	p := &fakeProvider{turns: []turn{
		{calls: []schema.ToolCall{call("c1", "weather", `{"city":"Quito"}`)}},
		{text: "Done."},
	}}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m", Tools: weatherTools(t),
		NeedsApproval: func(schema.ToolCall) bool { return true }}})
	if err != nil {
		t.Fatal(err)
	}
	evs := run(t, h, userHello)
	out := evs[len(evs)-1]["outcome"].(map[string]any)
	in := out["interrupts"].([]any)[0].(map[string]any)
	if out["type"] != "interrupt" || in["id"] != "c1" || in["reason"] != agui.InterruptReasonApproval || in["toolCallId"] != "c1" {
		t.Fatalf("outcome %v", out)
	}
	if strings.Contains(types(evs), "TOOL_CALL_RESULT") {
		t.Fatal("the tool must not run before approval")
	}

	body := `{"threadId":"t1","runId":"r2","messages":[
		{"id":"m1","role":"user","content":"weather in Quito?"},
		{"id":"m2","role":"assistant","toolCalls":[{"id":"c1","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Quito\"}"}}]}],
		"resume":[{"interruptId":"c1","status":"resolved","payload":{"approved":true}}]}`
	evs = run(t, h, body)
	got := types(evs)
	if !strings.Contains(got, "TOOL_CALL_RESULT") || !strings.Contains(got, "TEXT_MESSAGE_CONTENT") {
		t.Fatalf("resumed run: %s", got)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("model calls: %d", len(p.reqs))
	}
}

func TestHandler_ErrorsAndValidation(t *testing.T) {
	p := &fakeProvider{}
	h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m"}})
	if err != nil {
		t.Fatal(err)
	}
	evs := run(t, h, userHello)
	last := evs[len(evs)-1]
	if last["type"] != agui.EventRunError || last["message"] != "the agent run failed" {
		t.Fatalf("hidden error: %v", last)
	}
	hx, _ := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: &fakeProvider{}, Model: "m"}, ExposeErrors: true})
	if last := run(t, hx, userHello); !strings.Contains(last[len(last)-1]["message"].(string), "script exhausted") {
		t.Fatalf("exposed error: %v", last[len(last)-1])
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	for name, c := range map[string]struct {
		method, ctype, body string
		status              int
	}{
		"get":          {"GET", "", "", 405},
		"content type": {"POST", "text/plain", userHello, 415},
		"bad json":     {"POST", "application/json", "{", 400},
		"no ids":       {"POST", "application/json", `{"messages":[]}`, 400},
		"version":      {"POST", "application/json", `{"threadId":"t","runId":"r","protocolVersion":"2.0","messages":[]}`, 400},
		"unknown role": {"POST", "application/json", `{"threadId":"t","runId":"r","messages":[{"id":"1","role":"robot","content":"x"}]}`, 400},
		"audio part":   {"POST", "application/json", `{"threadId":"t","runId":"r","messages":[{"id":"1","role":"user","content":[{"type":"audio","source":{"type":"url","value":"x"}}]}]}`, 400},
		"bad resume":   {"POST", "application/json", `{"threadId":"t","runId":"r","messages":[],"resume":[{"interruptId":"x","status":"maybe"}]}`, 400},
		"tool no id":   {"POST", "application/json", `{"threadId":"t","runId":"r","messages":[{"id":"1","role":"tool","content":"x"}]}`, 400},
	} {
		t.Run(name, func(t *testing.T) {
			req, _ := http.NewRequest(c.method, srv.URL, strings.NewReader(c.body))
			if c.ctype != "" {
				req.Header.Set("Content-Type", c.ctype)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != c.status {
				t.Fatalf("status %d, want %d", resp.StatusCode, c.status)
			}
		})
	}
}

func TestHandler_MessageConversion(t *testing.T) {
	p := &fakeProvider{turns: []turn{{text: "ok"}}}
	h, _ := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m"}})
	body := `{"threadId":"t","runId":"r","context":[{"description":"user tier","value":"gold"}],"messages":[
		{"id":"1","role":"developer","content":"dev note"},
		{"id":"2","role":"user","content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"data","value":"aGk=","mimeType":"image/png"}}]},
		{"id":"3","role":"activity","activityType":"progress","content":{}},
		{"id":"4","role":"reasoning","content":"hidden"},
		{"id":"5","role":"tool","toolCallId":"x","content":"partial","error":"timeout"}]}`
	run(t, h, body)
	msgs := p.reqs[0].Messages
	if len(msgs) != 4 {
		t.Fatalf("messages: %+v", msgs)
	}
	if !strings.Contains(msgs[0].Text(), "user tier: gold") || msgs[1].Text() != "dev note" {
		t.Fatalf("context and developer: %q %q", msgs[0].Text(), msgs[1].Text())
	}
	if msgs[2].Content[1].Type != schema.ContentTypeImage || string(msgs[2].Content[1].Image.Data) != "hi" {
		t.Fatalf("image part: %+v", msgs[2].Content)
	}
	if msgs[3].Text() != "error: timeout\npartial" {
		t.Fatalf("tool error: %q", msgs[3].Text())
	}
}

// A paused turn makes several replies in one model call; each reaches
// the client once, streamed or not.
func TestHandler_PausedTurnRepliesReachTheClient(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := map[bool]string{true: "streaming", false: "generate"}[stream]
		t.Run(name, func(t *testing.T) {
			p := &fakeProvider{stream: stream, turns: []turn{
				{text: "Searching the web. ", paused: true},
				{text: "Go 1.27 is out."},
			}}
			h, err := agui.NewHandler(agui.Config{Agent: agent.Config{Provider: p, Model: "m",
				ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}}}})
			if err != nil {
				t.Fatal(err)
			}
			var text strings.Builder
			starts := 0
			for _, ev := range run(t, h, userHello) {
				switch ev["type"] {
				case agui.EventTextMessageContent:
					text.WriteString(ev["delta"].(string))
				case agui.EventTextMessageStart:
					starts++
				}
			}
			if text.String() != "Searching the web. Go 1.27 is out." || starts != 2 {
				t.Fatalf("text %q in %d messages, want both replies, once each", text.String(), starts)
			}
		})
	}
}
