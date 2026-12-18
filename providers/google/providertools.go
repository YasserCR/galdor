package google

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// defaultBuiltinTools are the declarations sent for a provider tool given
// by kind alone.
var defaultBuiltinTools = map[schema.ProviderToolKind]string{
	schema.ProviderToolWebSearch:     `{"googleSearch":{}}`,
	schema.ProviderToolWebFetch:      `{"urlContext":{}}`,
	schema.ProviderToolCodeExecution: `{"codeExecution":{}}`,
}

// toolTypeKinds maps the toolType of a built-in tool's call and response
// parts to the tool's kind.
var toolTypeKinds = map[string]schema.ProviderToolKind{
	"GOOGLE_SEARCH_WEB": schema.ProviderToolWebSearch,
	"URL_CONTEXT":       schema.ProviderToolWebFetch,
}

// builtinTools translates the request's provider tools into Gemini tool
// entries, one per tool.
func builtinTools(tools []schema.ProviderTool) ([]wireTool, error) {
	out := make([]wireTool, 0, len(tools))
	for _, t := range tools {
		if t.Kind == "" {
			return nil, fmt.Errorf("%w: provider tool without a Kind", provider.ErrInvalidRequest)
		}
		decl := t.Native
		if len(decl) == 0 {
			d, ok := defaultBuiltinTools[t.Kind]
			if !ok {
				return nil, fmt.Errorf("%w: Gemini has no %q tool; declare one with ProviderTool.Native",
					provider.ErrUnsupported, t.Kind)
			}
			decl = json.RawMessage(d)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(decl, &obj); err != nil || len(obj) == 0 {
			return nil, fmt.Errorf("%w: provider tool %q: Native must be a JSON object naming the tool",
				provider.ErrInvalidRequest, t.Kind)
		}
		out = append(out, wireTool{native: decl})
	}
	return out, nil
}

// builtinPart turns a built-in tool's part into a provider tool part.
func builtinPart(p wirePart) (schema.ContentPart, bool) {
	c := schema.ProviderToolContent{Provider: providerName, Raw: p.raw}
	switch {
	case p.ExecutableCode != nil:
		c.ID, c.Kind, c.Name = p.ExecutableCode.ID, schema.ProviderToolCodeExecution, "code_execution"
		c.Input, _ = json.Marshal(map[string]string{"language": p.ExecutableCode.Language, "code": p.ExecutableCode.Code})
		return schema.ProviderToolCallPart(c), true
	case p.CodeExecutionResult != nil:
		r := p.CodeExecutionResult
		c.ID, c.Kind, c.Name, c.Output = r.ID, schema.ProviderToolCodeExecution, "code_execution", r.Output
		if r.Outcome != "" && r.Outcome != "OUTCOME_OK" {
			c.Error = r.Outcome
		}
		return schema.ProviderToolResultPart(c), true
	case p.ToolCall != nil:
		c.ID, c.Kind, c.Name, c.Input = p.ToolCall.ID, toolTypeKinds[p.ToolCall.ToolType], toolTypeName(p.ToolCall.ToolType), p.ToolCall.Args
		return schema.ProviderToolCallPart(c), true
	case p.ToolResponse != nil:
		c.ID, c.Kind, c.Name = p.ToolResponse.ID, toolTypeKinds[p.ToolResponse.ToolType], toolTypeName(p.ToolResponse.ToolType)
		var resp struct {
			URLMetadata []struct {
				RetrievedURL string `json:"retrieved_url"`
				Status       string `json:"url_retrieval_status"`
			} `json:"url_metadata"`
		}
		if json.Unmarshal(p.ToolResponse.Response, &resp) == nil {
			for _, u := range resp.URLMetadata {
				if u.Status == "URL_RETRIEVAL_STATUS_SUCCESS" {
					c.Sources = append(c.Sources, schema.Source{URL: u.RetrievedURL})
				} else if c.Error == "" {
					c.Error = u.Status
				}
			}
		}
		return schema.ProviderToolResultPart(c), true
	}
	return schema.ContentPart{}, false
}

// toolIDPosition reads the position synthToolID put in a call's ID.
func toolIDPosition(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, "gfc_")
	if !ok {
		return 0, false
	}
	num, _, ok := strings.Cut(rest, "_")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(num)
	return n, err == nil && n >= 0
}

func toolTypeName(t string) string {
	switch t {
	case "GOOGLE_SEARCH_WEB":
		return "google_search"
	case "URL_CONTEXT":
		return "url_context"
	}
	return strings.ToLower(t)
}

// candidateMessage builds the assistant message from a candidate's parts
// and grounding metadata, in part order. Function calls become tool
// calls; built-in tool parts become provider tool parts; text cited by
// the grounding metadata gets its citations.
func candidateMessage(parts []wirePart, g *wireGrounding, u *wireURLContext) schema.Message {
	msg := schema.Message{Role: schema.RoleAssistant}
	// A function call's ID records its position among the content
	// parts and calls, which interleaveCalls restores on the way back.
	textAt := map[int]int{} // wire part index -> content index of its text
	// invoked records the tools the reply shows as toolCall and
	// toolResponse parts (server-side tool invocations); code execution
	// parts come back either way and say nothing about the others.
	invoked := map[schema.ProviderToolKind]bool{}
	for i, p := range parts {
		if bp, ok := builtinPart(p); ok {
			msg.Content = append(msg.Content, bp)
			if p.ToolCall != nil || p.ToolResponse != nil {
				invoked[bp.ProviderTool.Kind] = true
			}
			continue
		}
		switch {
		case p.FunctionCall != nil:
			msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
				ID:        synthToolID(p.FunctionCall.Name, len(msg.Content)+len(msg.ToolCalls)),
				Name:      p.FunctionCall.Name,
				Arguments: p.FunctionCall.Args,
				Signature: p.ThoughtSignature,
			})
		case p.Thought && p.Text != "":
			// Thought summaries (returned only when Request.Reasoning
			// asked for them) are surfaced as a separate thinking
			// part. Message.Text() skips it, so the reply stays clean.
			msg.Content = append(msg.Content, schema.ThinkingPart(p.Text))
		case p.Text != "":
			textAt[i] = len(msg.Content)
			msg.Content = append(msg.Content, schema.TextPart(p.Text))
		}
	}
	applyGrounding(msg.Content, textAt, g)
	// Without server-side tool invocations the response names what the
	// search and URL tools did only in its metadata; record it as parts,
	// which are not sent back.
	if invoked[schema.ProviderToolWebSearch] {
		g = nil
	}
	if invoked[schema.ProviderToolWebFetch] {
		u = nil
	}
	msg.Content = withMetadataParts(msg.Content, g, u)
	return msg
}

// applyGrounding attaches the grounding supports to the text parts they
// cite. A segment's offsets are bytes into the part partIndex names; a
// segment whose offsets do not match its text there (text the stream
// split and this adapter joined) is located by its text.
func applyGrounding(content []schema.ContentPart, textAt map[int]int, g *wireGrounding) {
	if g == nil {
		return
	}
	for _, s := range g.GroundingSupports {
		ci, start, end, ok := locateSegment(content, textAt, s.Segment.PartIndex, s.Segment.StartIndex, s.Segment.EndIndex, s.Segment.Text)
		if !ok {
			continue
		}
		part := &content[ci]
		if part.Grounding == nil {
			part.Grounding = &schema.Grounding{Provider: providerName, Citations: []schema.Citation{}}
		}
		for _, k := range s.GroundingChunkIndices {
			if k < 0 || k >= len(g.GroundingChunks) || g.GroundingChunks[k].Web == nil {
				continue
			}
			w := g.GroundingChunks[k].Web
			part.Grounding.Citations = append(part.Grounding.Citations, schema.Citation{
				URL: w.URI, Title: w.Title, Start: start, End: end,
			})
		}
	}
}

func locateSegment(content []schema.ContentPart, textAt map[int]int, partIndex, start, end int, text string) (int, int, int, bool) {
	if ci, ok := textAt[partIndex]; ok {
		t := content[ci].Text
		if start >= 0 && start <= end && end <= len(t) && (text == "" || t[start:end] == text) {
			return ci, start, end, true
		}
	}
	if text == "" {
		return 0, 0, 0, false
	}
	for ci, p := range content {
		if p.Type != schema.ContentTypeText {
			continue
		}
		if i := strings.Index(p.Text, text); i >= 0 {
			return ci, i, i + len(text), true
		}
	}
	return 0, 0, 0, false
}

// withMetadataParts records the searches and URL reads the metadata
// reports as provider tool parts, ahead of the reply's first text.
func withMetadataParts(content []schema.ContentPart, g *wireGrounding, u *wireURLContext) []schema.ContentPart {
	var parts []schema.ContentPart
	if g != nil && len(g.WebSearchQueries) > 0 {
		input, _ := json.Marshal(map[string][]string{"queries": g.WebSearchQueries})
		parts = append(parts, schema.ProviderToolCallPart(schema.ProviderToolContent{
			Kind: schema.ProviderToolWebSearch, Name: "google_search", Input: input, Provider: providerName,
		}))
		res := schema.ProviderToolContent{Kind: schema.ProviderToolWebSearch, Name: "google_search", Provider: providerName}
		for _, c := range g.GroundingChunks {
			if c.Web != nil {
				res.Sources = append(res.Sources, schema.Source{URL: c.Web.URI, Title: c.Web.Title})
			}
		}
		parts = append(parts, schema.ProviderToolResultPart(res))
	}
	if u != nil && len(u.URLMetadata) > 0 {
		res := schema.ProviderToolContent{Kind: schema.ProviderToolWebFetch, Name: "url_context", Provider: providerName}
		for _, m := range u.URLMetadata {
			if m.URLRetrievalStatus == "URL_RETRIEVAL_STATUS_SUCCESS" {
				res.Sources = append(res.Sources, schema.Source{URL: m.RetrievedURL})
			} else if res.Error == "" {
				res.Error = m.URLRetrievalStatus
			}
		}
		parts = append(parts, schema.ProviderToolResultPart(res))
	}
	if len(parts) == 0 {
		return content
	}
	at := len(content)
	for i, p := range content {
		if p.Type == schema.ContentTypeText {
			at = i
			break
		}
	}
	out := make([]schema.ContentPart, 0, len(content)+len(parts))
	out = append(out, content[:at]...)
	out = append(out, parts...)
	return append(out, content[at:]...)
}

// interleaveCalls puts function call parts back among the content parts
// where the reply had them. Gemini rejects a turn whose function calls
// and built-in tool parts come back in another order. content holds the
// wire form of each content part, nil for one that is not sent back;
// calls' IDs give their positions (synthToolID). A call whose ID holds no
// position goes last.
func interleaveCalls(content [][]wirePart, calls []schema.ToolCall, callPart func(schema.ToolCall) wirePart) []wirePart {
	type placed struct {
		pos  int
		part wirePart
	}
	var at []placed
	var tail []wirePart
	for _, tc := range calls {
		if pos, ok := toolIDPosition(tc.ID); ok {
			at = append(at, placed{pos, callPart(tc)})
		} else {
			tail = append(tail, callPart(tc))
		}
	}
	sort.SliceStable(at, func(i, j int) bool { return at[i].pos < at[j].pos })
	var out []wirePart
	next := 0 // the next content part to place
	for slot := 0; next < len(content) || len(at) > 0; slot++ {
		if len(at) > 0 && (at[0].pos <= slot || next == len(content)) {
			out = append(out, at[0].part)
			at = at[1:]
			continue
		}
		out = append(out, content[next]...)
		next++
	}
	return append(out, tail...)
}

// builtinWirePart returns the part a provider tool part goes back as: its
// raw form, when Gemini produced it. Parts recorded from metadata, and
// parts another API produced, are left out.
func builtinWirePart(p schema.ContentPart) (wirePart, bool) {
	c := p.ProviderTool
	if c == nil || c.Provider != providerName || len(c.Raw) == 0 {
		return wirePart{}, false
	}
	return wirePart{raw: c.Raw}, true
}
