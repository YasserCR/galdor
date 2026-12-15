package openai

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// responsesToolsProvider names the API whose output items the provider
// tool parts of this adapter carry: only the Responses API runs them.
const responsesToolsProvider = "openai.responses"

// defaultBuiltinTools are the declarations sent for a provider tool given
// by kind alone. Code interpreter runs in an automatic container, which
// the API reuses while a code_interpreter_call that used it stays in the
// conversation and the container is still active.
var defaultBuiltinTools = map[schema.ProviderToolKind]string{
	schema.ProviderToolWebSearch:     `{"type":"web_search"}`,
	schema.ProviderToolCodeExecution: `{"type":"code_interpreter","container":{"type":"auto"}}`,
}

// builtinItemKinds maps the output item types of built-in tools to their
// kinds.
var builtinItemKinds = map[string]schema.ProviderToolKind{
	"web_search_call":       schema.ProviderToolWebSearch,
	"code_interpreter_call": schema.ProviderToolCodeExecution,
}

// builtinTools translates the request's provider tools into Responses
// tool declarations, and returns the include values their output needs.
func builtinTools(tools []schema.ProviderTool) ([]respTool, []string, error) {
	var out []respTool
	var include []string
	for _, t := range tools {
		if t.Kind == "" {
			return nil, nil, fmt.Errorf("%w: provider tool without a Kind", provider.ErrInvalidRequest)
		}
		decl := t.Native
		if len(decl) == 0 {
			d, ok := defaultBuiltinTools[t.Kind]
			if !ok {
				return nil, nil, fmt.Errorf("%w: the Responses API has no %q tool; declare one with ProviderTool.Native",
					provider.ErrUnsupported, t.Kind)
			}
			decl = json.RawMessage(d)
		}
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(decl, &head); err != nil || head.Type == "" {
			return nil, nil, fmt.Errorf("%w: provider tool %q: Native must be a JSON object with a type",
				provider.ErrInvalidRequest, t.Kind)
		}
		out = append(out, respTool{native: decl})
		switch t.Kind {
		case schema.ProviderToolWebSearch:
			include = append(include, "web_search_call.action.sources")
		case schema.ProviderToolCodeExecution:
			include = append(include, "code_interpreter_call.outputs")
		}
	}
	return out, include, nil
}

// builtinPart turns a built-in tool's output item into a provider tool
// part. A Responses item records the call and its outcome at once, so it
// becomes one call part that also holds the sources or output.
func builtinPart(it *respItem) (schema.ContentPart, bool) {
	kind, ok := builtinItemKinds[it.Type]
	if !ok {
		return schema.ContentPart{}, false
	}
	var body struct {
		Status string `json:"status"`
		Action *struct {
			Type    string   `json:"type"`
			Query   string   `json:"query"`
			Queries []string `json:"queries"`
			URL     string   `json:"url"`
			Pattern string   `json:"pattern"`
			Sources []struct {
				URL   string `json:"url"`
				Title string `json:"title"`
			} `json:"sources"`
		} `json:"action"`
		Code        string `json:"code"`
		ContainerID string `json:"container_id"`
		Outputs     []struct {
			Type string `json:"type"`
			Logs string `json:"logs"`
		} `json:"outputs"`
	}
	_ = json.Unmarshal(it.raw, &body)
	c := schema.ProviderToolContent{
		ID: it.ID, Kind: kind, Name: it.Type,
		Provider: responsesToolsProvider, Raw: it.raw,
		Container: body.ContainerID,
	}
	if a := body.Action; a != nil {
		input := map[string]any{"type": a.Type}
		switch {
		case a.Query != "":
			input["query"] = a.Query
		case len(a.Queries) > 0:
			input["queries"] = a.Queries
		}
		if a.URL != "" {
			input["url"] = a.URL
		}
		if a.Pattern != "" {
			input["pattern"] = a.Pattern
		}
		c.Input, _ = json.Marshal(input)
		for _, s := range a.Sources {
			if s.URL != "" {
				c.Sources = append(c.Sources, schema.Source{URL: s.URL, Title: s.Title})
			}
		}
	}
	if body.Code != "" {
		c.Input, _ = json.Marshal(map[string]string{"code": body.Code})
	}
	for _, o := range body.Outputs {
		c.Output += o.Logs
	}
	if body.Status == "failed" {
		c.Error = "failed"
	}
	return schema.ProviderToolCallPart(c), true
}

// annotationsGrounding reads the url_citation annotations of an
// output_text. The API counts their indices in characters (Unicode code
// points); Citation counts bytes of text, so they are converted.
func annotationsGrounding(text string, raw json.RawMessage) *schema.Grounding {
	var anns []struct {
		Type       string `json:"type"`
		StartIndex int    `json:"start_index"`
		EndIndex   int    `json:"end_index"`
		URL        string `json:"url"`
		Title      string `json:"title"`
	}
	if json.Unmarshal(raw, &anns) != nil {
		return nil
	}
	g := &schema.Grounding{Provider: responsesToolsProvider, Raw: raw}
	for _, a := range anns {
		if a.Type != "url_citation" {
			continue
		}
		g.Citations = append(g.Citations, schema.Citation{
			URL: a.URL, Title: a.Title,
			Start: runeOffset(text, a.StartIndex), End: runeOffset(text, a.EndIndex),
		})
	}
	if len(g.Citations) == 0 {
		return nil
	}
	return g
}

// runeOffset is the byte offset in s of the character at index n,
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

// hasBuiltinContent reports whether a response's output holds a built-in
// tool item or cited text, which the reply then keeps part by part.
func hasBuiltinContent(output []respItem) bool {
	for i := range output {
		it := &output[i]
		if _, ok := builtinItemKinds[it.Type]; ok {
			return true
		}
		if it.Type == "message" {
			var parts []respContent
			if json.Unmarshal(it.Content, &parts) == nil {
				for _, p := range parts {
					if len(p.Annotations) > 0 && string(p.Annotations) != "[]" {
						return true
					}
				}
			}
		}
	}
	return false
}

// orderedContent builds the reply's content in output order: reasoning,
// built-in tool items and text, each output_text its own part with its
// citations. refused reports a refusal part.
func orderedContent(output []respItem) (content []schema.ContentPart, refused bool) {
	for i := range output {
		it := &output[i]
		if p, ok := builtinPart(it); ok {
			content = append(content, p)
			continue
		}
		switch it.Type {
		case "reasoning":
			if p, ok := reasoningPart(it); ok {
				content = append(content, p)
			}
		case "message":
			var parts []respContent
			if json.Unmarshal(it.Content, &parts) != nil {
				continue
			}
			for _, rp := range parts {
				switch rp.Type {
				case "output_text":
					if rp.Text == "" {
						continue
					}
					p := schema.TextPart(rp.Text)
					if len(rp.Annotations) > 0 {
						p.Grounding = annotationsGrounding(rp.Text, rp.Annotations)
					}
					content = append(content, p)
				case "refusal":
					content = append(content, schema.TextPart(rp.Refusal))
					refused = true
				}
			}
		}
	}
	return content, refused
}

// builtinItem returns the input item a provider tool part goes back as:
// the output item as the API sent it, when the Responses API produced it.
func builtinItem(p schema.ContentPart) (respItem, bool) {
	c := p.ProviderTool
	if c == nil || c.Provider != responsesToolsProvider || len(c.Raw) == 0 || !strings.HasSuffix(c.Name, "_call") {
		return respItem{}, false
	}
	return respItem{raw: c.Raw}, true
}
