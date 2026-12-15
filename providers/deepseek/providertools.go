package deepseek

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// defaultWebTools are the declarations sent for a provider tool given by
// kind alone. DeepSeek takes no options on them.
var defaultWebTools = map[schema.ProviderToolKind]string{
	schema.ProviderToolWebSearch: `{"type":"deepseek_web_search"}`,
	schema.ProviderToolWebFetch:  `{"type":"deepseek_read_url"}`,
}

// webToolKinds maps the type of a server tool call to its kind.
var webToolKinds = map[string]schema.ProviderToolKind{
	"deepseek_web_search": schema.ProviderToolWebSearch,
	"deepseek_read_url":   schema.ProviderToolWebFetch,
}

func webTools(tools []schema.ProviderTool) ([]wireTool, error) {
	out := make([]wireTool, 0, len(tools))
	for _, t := range tools {
		if t.Kind == "" {
			return nil, fmt.Errorf("%w: provider tool without a Kind", provider.ErrInvalidRequest)
		}
		decl := t.Native
		if len(decl) == 0 {
			d, ok := defaultWebTools[t.Kind]
			if !ok {
				return nil, fmt.Errorf("%w: deepseek has no %q tool", provider.ErrUnsupported, t.Kind)
			}
			decl = json.RawMessage(d)
		}
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(decl, &head); err != nil || head.Type == "" {
			return nil, fmt.Errorf("%w: provider tool %q: Native must be a JSON object with a type",
				provider.ErrInvalidRequest, t.Kind)
		}
		out = append(out, wireTool{native: decl})
	}
	return out, nil
}

// hasWebSearch reports whether the request declares DeepSeek's web
// search.
func hasWebSearch(tools []schema.ProviderTool) bool {
	for _, t := range tools {
		if isWebSearch(t) {
			return true
		}
	}
	return false
}

// isWebSearch reports whether t declares DeepSeek's web search, by kind
// or by a native declaration of its type.
func isWebSearch(t schema.ProviderTool) bool {
	if len(t.Native) == 0 {
		return t.Kind == schema.ProviderToolWebSearch
	}
	var head struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(t.Native, &head) == nil && head.Type == "deepseek_web_search"
}

// wireStep is one step of server_tool_calls: the model's thinking for
// the step and the web tool calls it made.
type wireStep struct {
	Index            int               `json:"index"`
	ReasoningContent *string           `json:"reasoning_content,omitempty"`
	Calls            []json.RawMessage `json:"calls"`
}

// stepParts turns the reply's server tool steps into provider tool parts,
// one per call. A call records its outcome too, so each becomes one call
// part holding its sources or error. Each part's Raw is its step with
// that call alone, in DeepSeek's wire format; stepsFromParts joins them
// back into the steps the reply had.
func stepParts(steps []json.RawMessage) []schema.ContentPart {
	var out []schema.ContentPart
	for _, raw := range steps {
		var step wireStep
		if json.Unmarshal(raw, &step) != nil {
			continue
		}
		for i, call := range step.Calls {
			one := step
			one.Calls = []json.RawMessage{call}
			if i > 0 {
				one.ReasoningContent = nil // the step's thinking rides its first call
			}
			stepRaw, err := json.Marshal(one)
			if err != nil {
				continue
			}
			out = append(out, schema.ProviderToolCallPart(callContent(call, stepRaw)))
		}
	}
	return out
}

func callContent(call, stepRaw json.RawMessage) schema.ProviderToolContent {
	var c struct {
		ID      string          `json:"id"`
		Type    string          `json:"type"`
		Kind    string          `json:"kind"`
		Action  json.RawMessage `json:"action"`
		Status  string          `json:"status"`
		Sources []struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"sources"`
		Page *struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"page"`
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(call, &c)
	out := schema.ProviderToolContent{
		ID: c.ID, Kind: webToolKinds[c.Type], Name: c.Type, Input: c.Action,
		Provider: providerName, Raw: stepRaw,
	}
	for _, s := range c.Sources {
		if s.URL != "" {
			out.Sources = append(out.Sources, schema.Source{URL: s.URL, Title: s.Title})
		}
	}
	if c.Page != nil && c.Page.URL != "" {
		out.Sources = append(out.Sources, schema.Source{URL: c.Page.URL, Title: c.Page.Title})
	}
	switch {
	case len(c.Error) > 0 && string(c.Error) != "null":
		out.Error = errorCode(c.Error)
	case c.Status == "failed":
		out.Error = "failed"
	}
	return out
}

// errorCode reads a call's error, a code string or an object holding
// one.
func errorCode(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Code    string `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &obj)
	for _, v := range []string{obj.Code, obj.Type, obj.Message} {
		if v != "" {
			return v
		}
	}
	return string(raw)
}

// stepsFromParts rebuilds server_tool_calls from the provider tool parts
// this adapter produced: consecutive calls of one step join into it.
// Parts another API produced are left out.
func stepsFromParts(parts []schema.ContentPart) []json.RawMessage {
	var steps []wireStep
	for _, p := range parts {
		c := p.ProviderTool
		if !p.IsProviderTool() || c == nil || c.Provider != providerName || len(c.Raw) == 0 {
			continue
		}
		var step wireStep
		if json.Unmarshal(c.Raw, &step) != nil {
			continue
		}
		if n := len(steps); n > 0 && steps[n-1].Index == step.Index {
			steps[n-1].Calls = append(steps[n-1].Calls, step.Calls...)
			continue
		}
		steps = append(steps, step)
	}
	out := make([]json.RawMessage, 0, len(steps))
	for _, s := range steps {
		if raw, err := json.Marshal(s); err == nil {
			out = append(out, raw)
		}
	}
	return out
}

// annotationsGrounding reads the reply's url_citation annotations. Their
// indices count Unicode code points of the content; Citation counts
// bytes.
func annotationsGrounding(text string, raw json.RawMessage) *schema.Grounding {
	var anns []struct {
		Type        string `json:"type"`
		URLCitation struct {
			URL        string `json:"url"`
			Title      string `json:"title"`
			StartIndex int    `json:"start_index"`
			EndIndex   int    `json:"end_index"`
		} `json:"url_citation"`
	}
	if json.Unmarshal(raw, &anns) != nil {
		return nil
	}
	g := &schema.Grounding{Provider: providerName, Raw: raw}
	for _, a := range anns {
		if a.Type != "url_citation" || a.URLCitation.URL == "" {
			continue
		}
		u := a.URLCitation
		title := u.Title
		if title == u.URL {
			title = "" // DeepSeek repeats the URL when it has no title
		}
		g.Citations = append(g.Citations, schema.Citation{
			URL: u.URL, Title: title,
			Start: runeOffset(text, u.StartIndex), End: runeOffset(text, u.EndIndex),
		})
	}
	if len(g.Citations) == 0 {
		return nil
	}
	return g
}

// runeOffset is the byte offset in s of the code point at index n,
// clamped to len(s).
func runeOffset(s string, n int) int {
	if n <= 0 {
		return 0
	}
	i := 0
	for off := range s {
		if i == n {
			return off
		}
		i++
	}
	return len(s)
}

// joinThinking joins the text of a message's thinking parts.
func joinThinking(parts []schema.ContentPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == schema.ContentTypeThinking {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}
