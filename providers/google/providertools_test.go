package google

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

var timeTool = []schema.ToolDef{{Name: "local_time", Schema: json.RawMessage(`{"type":"object"}`)}}

func TestBuiltinTools_Declarations(t *testing.T) {
	t.Parallel()
	all := []schema.ProviderTool{{Kind: schema.ProviderToolWebSearch}, {Kind: schema.ProviderToolWebFetch}, {Kind: schema.ProviderToolCodeExecution}}
	out, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")}, ProviderTools: all})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Tools)
	if string(b) != `[{"googleSearch":{}},{"urlContext":{}},{"codeExecution":{}}]` {
		t.Errorf("tools = %s", b)
	}
	if out.ToolConfig != nil {
		t.Errorf("toolConfig = %+v, want none without function declarations", out.ToolConfig)
	}

	out, err = buildRequest(provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		Tools: timeTool, ToolChoice: provider.ToolChoiceAuto, ProviderTools: all[:1]})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(out.ToolConfig)
	if string(b) != `{"functionCallingConfig":{"mode":"AUTO"},"includeServerSideToolInvocations":true}` {
		t.Errorf("toolConfig = %s", b)
	}

	_, err = buildRequest(provider.Request{Model: "m", ProviderTools: []schema.ProviderTool{{Kind: "image_generation"}}})
	if !errors.Is(err, provider.ErrUnsupported) {
		t.Errorf("unknown kind: err = %v", err)
	}
}

// mixedReply is a reply in the shape Gemini returns with
// includeServerSideToolInvocations: a function call, then URL context's
// call and response, each with a thought signature.
const mixedReply = `{"candidates":[{"content":{"role":"model","parts":[
  {"functionCall":{"name":"local_time","args":{"city":"Lima"},"id":"call_1"},"thoughtSignature":"SIG_FC"},
  {"toolCall":{"toolType":"URL_CONTEXT","args":{"urls":["https://go.dev/doc/devel/release"]},"id":"call_2"},"thoughtSignature":"SIG_TC"},
  {"toolResponse":{"toolType":"URL_CONTEXT","response":{"url_metadata":[{"retrieved_url":"https://go.dev/doc/devel/release","url_retrieval_status":"URL_RETRIEVAL_STATUS_SUCCESS"}]},"id":"call_2"},"thoughtSignature":"SIG_TR"},
  {"executableCode":{"language":"PYTHON","code":"print(1)","id":"call_3"}},
  {"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1\n","id":"call_3"}}
]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`

// TestBuiltinTools_MixedTurnKeepsItsOrder checks that built-in tool parts
// decode into provider tool parts and that the turn goes back with its
// function call where the reply had it: Gemini rejects any other order.
func TestBuiltinTools_MixedTurnKeepsItsOrder(t *testing.T) {
	t.Parallel()
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, mixedReply)
	}))
	t.Cleanup(srv.Close)
	p := newTestProvider(t, srv)
	tools := []schema.ProviderTool{{Kind: schema.ProviderToolWebFetch}, {Kind: schema.ProviderToolCodeExecution}}
	req := provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")}, Tools: timeTool, ProviderTools: tools}
	resp, err := p.Generate(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 4 || len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("content = %+v, calls = %+v", c, resp.Message.ToolCalls)
	}
	if tc := c[0].ProviderTool; tc.Kind != schema.ProviderToolWebFetch || tc.Name != "url_context" || tc.ID != "call_2" {
		t.Errorf("url context call = %+v", tc)
	}
	if tr := c[1].ProviderTool; len(tr.Sources) != 1 || tr.Sources[0].URL != "https://go.dev/doc/devel/release" {
		t.Errorf("url context response = %+v", tr)
	}
	if ex := c[2].ProviderTool; ex.Kind != schema.ProviderToolCodeExecution || !strings.Contains(string(ex.Input), "print(1)") {
		t.Errorf("executable code = %+v", ex)
	}
	if res := c[3].ProviderTool; res.Output != "1\n" || res.Error != "" {
		t.Errorf("code result = %+v", res)
	}

	call := resp.Message.ToolCalls[0]
	req.Messages = append(req.Messages, resp.Message, schema.ToolResultMessage(call.ID, "14:05"))
	if _, err := p.Generate(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Contents []struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal([]byte(bodies[1]), &sent); err != nil {
		t.Fatal(err)
	}
	var want struct {
		Candidates []struct {
			Content struct {
				Parts []json.RawMessage `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal([]byte(mixedReply), &want)
	got, orig := sent.Contents[1].Parts, want.Candidates[0].Content.Parts
	if len(got) != len(orig) {
		t.Fatalf("model turn sent with %d parts, want %d", len(got), len(orig))
	}
	if !strings.Contains(string(got[0]), `"functionCall"`) || !strings.Contains(string(got[0]), "SIG_FC") {
		t.Errorf("part 0 = %s, want the function call with its signature", got[0])
	}
	for i := 1; i < len(orig); i++ {
		if !sameJSON(got[i], orig[i]) {
			t.Errorf("part %d sent as %s\nwant %s", i, got[i], orig[i])
		}
	}
}

func TestInterleaveCalls(t *testing.T) {
	t.Parallel()
	text := func(s string) []wirePart { return []wirePart{{Text: s}} }
	callPart := func(tc schema.ToolCall) wirePart { return wirePart{FunctionCall: &wireFunctionCall{Name: tc.Name}} }
	order := func(parts []wirePart) string {
		var s []string
		for _, p := range parts {
			if p.FunctionCall != nil {
				s = append(s, "call:"+p.FunctionCall.Name)
			} else {
				s = append(s, p.Text)
			}
		}
		return strings.Join(s, " ")
	}
	content := [][]wirePart{text("a"), nil, text("b")}
	for name, tc := range map[string]struct {
		calls []schema.ToolCall
		want  string
	}{
		"first":         {[]schema.ToolCall{{ID: synthToolID("x", 0), Name: "x"}}, "call:x a b"},
		"between":       {[]schema.ToolCall{{ID: synthToolID("x", 2), Name: "x"}}, "a call:x b"},
		"last":          {[]schema.ToolCall{{ID: synthToolID("x", 3), Name: "x"}}, "a b call:x"},
		"two in a row":  {[]schema.ToolCall{{ID: synthToolID("x", 1), Name: "x"}, {ID: synthToolID("y", 2), Name: "y"}}, "a call:x call:y b"},
		"no position":   {[]schema.ToolCall{{ID: "call_9", Name: "x"}}, "a b call:x"},
		"out of range":  {[]schema.ToolCall{{ID: synthToolID("x", 40), Name: "x"}}, "a b call:x"},
		"unsorted pair": {[]schema.ToolCall{{ID: synthToolID("y", 4), Name: "y"}, {ID: synthToolID("x", 0), Name: "x"}}, "call:x a b call:y"},
	} {
		if got := order(interleaveCalls(content, tc.calls, callPart)); got != tc.want {
			t.Errorf("%s: order = %q, want %q", name, got, tc.want)
		}
	}
}

// TestBuiltinTools_GroundingWithoutInvocationParts checks a reply that
// reports its tools in metadata only: the searches and reads become
// provider tool parts that are not sent back, and the cited text gets
// citations at byte offsets.
func TestBuiltinTools_GroundingWithoutInvocationParts(t *testing.T) {
	t.Parallel()
	text := "Según go.dev, Go 1.27.5 salió."
	cited := "Go 1.27.5 salió"
	start := strings.Index(text, cited)
	body, _ := json.Marshal(map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}},
			"finishReason": "STOP",
			"groundingMetadata": map[string]any{
				"webSearchQueries": []string{"go release"},
				"groundingChunks":  []any{map[string]any{"web": map[string]any{"uri": "https://go.dev/dl/", "title": "go.dev"}}},
				"groundingSupports": []any{map[string]any{
					"segment":               map[string]any{"startIndex": start, "endIndex": start + len(cited), "text": cited},
					"groundingChunkIndices": []int{0},
				}},
			},
			"urlContextMetadata": map[string]any{"urlMetadata": []any{
				map[string]any{"retrievedUrl": "https://go.dev/x", "urlRetrievalStatus": "URL_RETRIEVAL_STATUS_PAYWALL"},
			}},
		}},
	})
	var r generateResponse
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	c := responseFromWire(&r, body).Message.Content
	if len(c) != 4 {
		t.Fatalf("content = %+v", c)
	}
	if call := c[0].ProviderTool; call.Kind != schema.ProviderToolWebSearch || len(call.Raw) != 0 || !sameJSON(call.Input, []byte(`{"queries":["go release"]}`)) {
		t.Errorf("search call = %+v", call)
	}
	if res := c[1].ProviderTool; len(res.Sources) != 1 || res.Sources[0].URL != "https://go.dev/dl/" {
		t.Errorf("search result = %+v", res)
	}
	if fetch := c[2].ProviderTool; fetch.Kind != schema.ProviderToolWebFetch || fetch.Error != "URL_RETRIEVAL_STATUS_PAYWALL" {
		t.Errorf("url context = %+v", fetch)
	}
	g := c[3].Grounding
	if g == nil || len(g.Citations) != 1 {
		t.Fatalf("grounding = %+v", g)
	}
	if span := c[3].Text[g.Citations[0].Start:g.Citations[0].End]; span != cited {
		t.Errorf("cited span = %q", span)
	}

	// Parts recorded from metadata carry no raw form and are not sent.
	out, err := buildRequest(provider.Request{Model: "m", Messages: []schema.Message{
		schema.UserMessage("q"), {Role: schema.RoleAssistant, Content: c}, schema.UserMessage("more"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out.Contents[1])
	if string(b) != `{"role":"model","parts":[{"text":"Según go.dev, Go 1.27.5 salió."}]}` {
		t.Errorf("model turn = %s", b)
	}
}

// TestBuiltinTools_StreamLocatesSplitCitations checks a streamed reply
// whose text arrives in pieces: the citations are placed by the cited
// text, and the code execution parts are kept.
func TestBuiltinTools_StreamLocatesSplitCitations(t *testing.T) {
	t.Parallel()
	frames := []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)","id":"c1"},"thoughtSignature":"S"}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1\n","id":"c1"}}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"The answer is "}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"one, per go.dev."}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"S2"}]},"finishReason":"STOP",
		  "groundingMetadata":{"groundingChunks":[{"web":{"uri":"https://go.dev","title":"go.dev"}}],
		  "groundingSupports":[{"segment":{"endIndex":30,"text":"The answer is one, per go.dev"},"groundingChunkIndices":[0]}]}}],
		  "usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":4}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		for _, f := range frames {
			_, _ = io.WriteString(w, "data: "+strings.ReplaceAll(f, "\n", "")+"\n\n")
		}
	}))
	t.Cleanup(srv.Close)
	p := newTestProvider(t, srv)
	s := mustStream(t, p, provider.Request{Model: "m", Messages: []schema.Message{schema.UserMessage("q")},
		ProviderTools: []schema.ProviderTool{{Kind: schema.ProviderToolCodeExecution}}})
	defer func() { _ = s.Close() }()
	resp, err := provider.CollectStream(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 3 || c[0].ProviderTool == nil || c[1].ProviderTool == nil {
		t.Fatalf("content = %+v", c)
	}
	if c[2].Text != "The answer is one, per go.dev." || c[2].Grounding == nil {
		t.Fatalf("text = %+v", c[2])
	}
	cit := c[2].Grounding.Citations[0]
	if span := c[2].Text[cit.Start:cit.End]; span != "The answer is one, per go.dev" {
		t.Errorf("cited span = %q", span)
	}
}

func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}

// TestBuiltinTools_MetadataKeptWithCodeExecution checks that code
// execution parts, which come back whether or not server-side tool
// invocations were asked for, do not hide the search the metadata
// reports; a search the reply shows as parts is not recorded twice.
func TestBuiltinTools_MetadataKeptWithCodeExecution(t *testing.T) {
	t.Parallel()
	const grounding = `"groundingMetadata":{"webSearchQueries":["latest go release"],
	  "groundingChunks":[{"web":{"uri":"https://go.dev/doc/devel/release","title":"go.dev"}}],
	  "groundingSupports":[{"segment":{"partIndex":PI,"startIndex":0,"endIndex":31,"text":"Go 1.27.5 is the latest release"},"groundingChunkIndices":[0]}]}`
	code := `{"executableCode":{"language":"PYTHON","code":"print(2027-2009)"}},{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"18\n"}},`
	search := `{"toolCall":{"toolType":"GOOGLE_SEARCH_WEB","args":{"queries":["latest go release"]},"id":"s1"}},` +
		`{"toolResponse":{"toolType":"GOOGLE_SEARCH_WEB","response":{"search_suggestions":"x"},"id":"s1"}},`
	text := `{"text":"Go 1.27.5 is the latest release; Go is 18 years old."}`
	for _, tc := range []struct {
		name, parts, pi, want string
	}{
		{"metadata only", code + text, "2", "call:code_execution,result:code_execution,call:web_search,result:web_search,text"},
		{"search as parts", search + code + text, "4", "call:web_search,result:web_search,call:code_execution,result:code_execution,text"},
	} {
		body := []byte(`{"candidates":[{"content":{"role":"model","parts":[` + tc.parts + `]},"finishReason":"STOP",` +
			strings.Replace(grounding, "PI", tc.pi, 1) + `}]}`)
		var r generateResponse
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatal(tc.name, err)
		}
		var got []string
		for _, p := range responseFromWire(&r, body).Message.Content {
			switch p.Type {
			case schema.ContentTypeProviderToolCall:
				got = append(got, "call:"+string(p.ProviderTool.Kind))
			case schema.ContentTypeProviderToolResult:
				got = append(got, "result:"+string(p.ProviderTool.Kind))
			default:
				if p.Grounding == nil || len(p.Grounding.Citations) != 1 {
					t.Errorf("%s: text citations = %+v", tc.name, p.Grounding)
				}
				got = append(got, string(p.Type))
			}
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("%s: parts = %s\nwant %s", tc.name, strings.Join(got, ","), tc.want)
		}
	}
}
