package deepseek

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Web search together with function tools.
//
// DeepSeek takes function tools together with deepseek_web_search only
// in thinking mode, and its docs say other tools cannot be used with web
// search yet. In testing, a turn that needed both a function and a
// search skipped the search about half the time, while a request with
// web search alone searched every time. So when a request has both, the
// model gets web search as a function, and each call to it runs as a
// separate request holding only the web search tool. The caller sees
// the search as provider tool parts, as with native search.

const (
	searchFuncName = "web_search"

	// maxSearchRounds caps the model turns of one reply that search, so
	// a model that keeps searching still has to answer.
	maxSearchRounds = 4
)

var searchFuncDecl = wireTool{Type: "function", Function: &wireFuncDecl{
	Name:        searchFuncName,
	Description: "Search the web for current information and return a short answer with its sources.",
	Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"What to look up on the web"}},"required":["query"]}`),
}}

// delegatesSearch reports whether req runs web search through the
// search function.
func delegatesSearch(req provider.Request) bool {
	return len(req.Tools) > 0 && hasWebSearch(req.ProviderTools)
}

// searchRound is one model turn that called the search function: the
// turn as DeepSeek returned it, and the tool messages that answered its
// searches. It rides the Raw of the round's last part, so the round goes
// back to DeepSeek as it ran.
type searchRound struct {
	Assistant wireMessage   `json:"assistant"`
	Results   []wireMessage `json:"results"`
}

type searchRoundRaw struct {
	Round *searchRound `json:"search_round"`
}

// roundFromPart returns the round a part records, or nil.
func roundFromPart(p schema.ContentPart) *searchRound {
	c := p.ProviderTool
	if !p.IsProviderTool() || c == nil || c.Provider != providerName || len(c.Raw) == 0 {
		return nil
	}
	var r searchRoundRaw
	if json.Unmarshal(c.Raw, &r) != nil {
		return nil
	}
	return r.Round
}

func splitSearchCalls(calls []wireToolCall) (search, others []wireToolCall) {
	for _, c := range calls {
		if c.Function.Name == searchFuncName {
			search = append(search, c)
		} else {
			others = append(others, c)
		}
	}
	return search, others
}

// searchResult is what one search call returned.
type searchResult struct {
	call    wireToolCall
	query   string
	answer  string
	sources []schema.Source
	err     string
}

// runRound runs the searches a model turn asked for and records the
// round. msg is the turn as DeepSeek returned it; round counts from 1.
func (p *Provider) runRound(ctx context.Context, req provider.Request, msg wireMessage, search []wireToolCall, round int) (searchRound, []schema.ContentPart, schema.Usage, error) {
	if round > maxSearchRounds+1 {
		return searchRound{}, nil, schema.Usage{}, provider.Classify(&provider.APIError{
			Provider: providerName, Kind: provider.ErrServer,
			Message: fmt.Sprintf("model kept calling %s after %d rounds", searchFuncName, maxSearchRounds),
		})
	}
	results := make([]searchResult, len(search))
	usages := make([]schema.Usage, len(search))
	errs := make([]error, len(search))
	var wg sync.WaitGroup
	for i, c := range search {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], usages[i], errs[i] = p.search(ctx, req, c, round > maxSearchRounds)
		}()
	}
	wg.Wait()

	var usage schema.Usage
	for i := range search {
		if errs[i] != nil {
			return searchRound{}, nil, schema.Usage{}, errs[i]
		}
		usage = usage.Add(usages[i])
	}

	rec := searchRound{Assistant: asSent(msg)}
	for _, r := range results {
		rec.Results = append(rec.Results, r.toolMessage())
	}
	raw, err := json.Marshal(searchRoundRaw{Round: &rec})
	if err != nil {
		return searchRound{}, nil, schema.Usage{}, err
	}

	// The turn's own thinking and text, then each search as a call and
	// its result; the round's record goes on the last part.
	visible := msg
	visible.ToolCalls = nil
	parts := messageFromWire(visible).Content
	for i, r := range results {
		in, _ := json.Marshal(map[string]string{"query": r.query})
		parts = append(parts, schema.ProviderToolCallPart(schema.ProviderToolContent{
			ID: r.call.ID, Kind: schema.ProviderToolWebSearch, Name: searchFuncName, Input: in, Provider: providerName,
		}))
		res := schema.ProviderToolContent{
			ID: r.call.ID, Kind: schema.ProviderToolWebSearch, Name: searchFuncName,
			Sources: r.sources, Error: r.err, Provider: providerName,
		}
		if i == len(results)-1 {
			res.Raw = raw
		}
		parts = append(parts, schema.ProviderToolResultPart(res))
	}
	return rec, parts, usage, nil
}

// search runs one search call as its own request. Past the round limit
// it answers without searching, so the model answers with what it has.
func (p *Provider) search(ctx context.Context, req provider.Request, call wireToolCall, overLimit bool) (searchResult, schema.Usage, error) {
	r := searchResult{call: call}
	var args struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
	r.query = strings.TrimSpace(args.Query)
	switch {
	case overLimit:
		r.err = "search_limit_reached"
		return r, schema.Usage{}, nil
	case r.query == "":
		r.err = "missing_query"
		return r, schema.Usage{}, nil
	}
	// The search request does not think even when the reply does: with
	// thinking, DeepSeek runs a deep search of up to about 20 tool calls
	// per request, and in testing a thinking reply searched in several
	// rounds, multiplying that cost. The reply's own turns still think.
	resp, err := p.Generate(ctx, provider.Request{
		Model:         req.Model,
		MaxTokens:     req.MaxTokens,
		Metadata:      req.Metadata,
		ProviderTools: searchTools(req.ProviderTools),
		// Given the bare query, the model sometimes answered from memory;
		// told to search, it searched every time in testing.
		Messages: []schema.Message{schema.UserMessage("Search the web for: " + r.query + "\nAnswer briefly from what you find.")},
	})
	if err != nil {
		return r, schema.Usage{}, err
	}
	r.answer = resp.Message.Text()
	r.sources = replySources(resp.Message)
	return r, resp.Usage, nil
}

// toolMessage is the function result the model reads.
func (r searchResult) toolMessage() wireMessage {
	type source struct {
		URL   string `json:"url"`
		Title string `json:"title,omitempty"`
	}
	body := struct {
		Query   string   `json:"query,omitempty"`
		Answer  string   `json:"answer,omitempty"`
		Sources []source `json:"sources,omitempty"`
		Error   string   `json:"error,omitempty"`
	}{Query: r.query, Answer: r.answer, Error: r.err}
	for _, s := range r.sources {
		body.Sources = append(body.Sources, source(s))
	}
	b, _ := json.Marshal(body)
	return wireMessage{Role: "tool", ToolCallID: r.call.ID, Content: jsonString(string(b))}
}

// replySources lists the pages a search reply cites, or, when it cites
// none, the pages its searches returned.
func replySources(m schema.Message) []schema.Source {
	var out []schema.Source
	seen := map[string]bool{}
	add := func(url, title string) {
		if url != "" && !seen[url] {
			seen[url] = true
			out = append(out, schema.Source{URL: url, Title: title})
		}
	}
	for _, p := range m.Content {
		if p.Grounding != nil {
			for _, c := range p.Grounding.Citations {
				add(c.URL, c.Title)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, p := range m.Content {
		if p.IsProviderTool() && p.ProviderTool != nil {
			for _, s := range p.ProviderTool.Sources {
				add(s.URL, s.Title)
			}
		}
	}
	return out
}

// searchTools keeps the web search declarations of a request's provider
// tools.
func searchTools(tools []schema.ProviderTool) []schema.ProviderTool {
	var out []schema.ProviderTool
	for _, t := range tools {
		if isWebSearch(t) {
			out = append(out, t)
		}
	}
	return out
}

// asSent is a returned turn as it goes back in the history.
func asSent(m wireMessage) wireMessage {
	m.Role = "assistant"
	m.Annotations = nil
	var text string
	if len(m.Content) > 0 {
		_ = json.Unmarshal(m.Content, &text)
	}
	m.Content = nil
	if text != "" {
		m.Content = jsonString(text)
	}
	return m
}

func toolCallsFromWire(calls []wireToolCall) []schema.ToolCall {
	out := make([]schema.ToolCall, 0, len(calls))
	for _, tc := range calls {
		out = append(out, schema.ToolCall{
			ID: tc.ID, Name: tc.Function.Name, Arguments: json.RawMessage(tc.Function.Arguments),
		})
	}
	return out
}

// continueAfterRound adds a search round to the history for the next
// turn. A forced tool choice was met by the search call; forcing it
// again would make the model search instead of answering.
func continueAfterRound(wire *chatRequest, rec searchRound) {
	wire.Messages = append(wire.Messages, rec.Assistant)
	wire.Messages = append(wire.Messages, rec.Results...)
	if string(wire.ToolChoice) == `"required"` {
		wire.ToolChoice = json.RawMessage(`"auto"`)
	}
}
