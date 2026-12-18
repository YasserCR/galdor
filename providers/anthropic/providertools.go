package anthropic

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// defaultServerTools are the declarations sent for a provider tool given
// by kind alone. Each is the tool version that every model taking the
// tool accepts, on every platform that offers it, without a beta header;
// it is called directly rather than from code execution. Newer versions
// (dynamic filtering, response inclusion) are chosen with
// schema.ProviderTool.Native.
var defaultServerTools = map[schema.ProviderToolKind]string{
	schema.ProviderToolWebSearch:     `{"type":"web_search_20250305","name":"web_search"}`,
	schema.ProviderToolWebFetch:      `{"type":"web_fetch_20250910","name":"web_fetch"}`,
	schema.ProviderToolCodeExecution: `{"type":"code_execution_20250825","name":"code_execution"}`,
}

// serverToolKinds maps the names server_tool_use blocks carry to the
// kind of tool behind them. Code execution runs as two sub-tools.
var serverToolKinds = map[string]schema.ProviderToolKind{
	"web_search":                 schema.ProviderToolWebSearch,
	"web_fetch":                  schema.ProviderToolWebFetch,
	"code_execution":             schema.ProviderToolCodeExecution,
	"bash_code_execution":        schema.ProviderToolCodeExecution,
	"text_editor_code_execution": schema.ProviderToolCodeExecution,
}

// serverTools translates the request's provider tools into declarations,
// and returns the kind of each declared tool by name, which tells the
// kind of the calls the reply holds.
func serverTools(tools []schema.ProviderTool) ([]wireTool, map[string]schema.ProviderToolKind, error) {
	if len(tools) == 0 {
		return nil, nil, nil
	}
	out := make([]wireTool, 0, len(tools))
	kinds := map[string]schema.ProviderToolKind{}
	for _, t := range tools {
		if t.Kind == "" {
			return nil, nil, fmt.Errorf("%w: provider tool without a Kind", provider.ErrInvalidRequest)
		}
		decl := t.Native
		if len(decl) == 0 {
			d, ok := defaultServerTools[t.Kind]
			if !ok {
				return nil, nil, fmt.Errorf("%w: anthropic has no %q server tool; declare it with ProviderTool.Native",
					provider.ErrUnsupported, t.Kind)
			}
			decl = json.RawMessage(d)
		}
		var head struct {
			Type string `json:"type"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(decl, &head); err != nil || head.Type == "" {
			return nil, nil, fmt.Errorf("%w: provider tool %q: Native must be a JSON object with a type",
				provider.ErrInvalidRequest, t.Kind)
		}
		kinds[head.Name] = t.Kind
		out = append(out, wireTool{native: decl})
	}
	return out, kinds, nil
}

// kindOf is the kind of the server tool named name.
func kindOf(name string, declared map[string]schema.ProviderToolKind) schema.ProviderToolKind {
	if k, ok := declared[name]; ok {
		return k
	}
	return serverToolKinds[name]
}

// isServerToolResult reports whether a block type is a server tool's
// result: web_search_tool_result, bash_code_execution_tool_result and
// the like. A client tool's tool_result and the MCP connector's blocks,
// which this adapter does not request, are not.
func isServerToolResult(typ string) bool {
	return strings.HasSuffix(typ, "_tool_result") && typ != "tool_result" && typ != "mcp_tool_result"
}

// contentDecoder turns response blocks into content parts. It remembers
// each server tool call so the result that follows gets its kind and
// name.
type contentDecoder struct {
	declared  map[string]schema.ProviderToolKind
	calls     map[string]string // server tool call id -> tool name
	container string
}

func newContentDecoder(declared map[string]schema.ProviderToolKind, container string) *contentDecoder {
	return &contentDecoder{declared: declared, calls: map[string]string{}, container: container}
}

// part decodes a text, server_tool_use or server tool result block. ok is
// false for any other block, which the caller handles itself.
func (d *contentDecoder) part(b wireContentBlock) (schema.ContentPart, bool) {
	switch {
	case b.Type == "text" && len(b.Citations) > 0 && string(b.Citations) != "null":
		p := schema.TextPart(b.Text)
		p.Grounding = groundingFromWire(b.Citations)
		return p, true
	case b.Type == "server_tool_use":
		d.calls[b.ID] = b.Name
		input := b.Input
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		c := schema.ProviderToolContent{
			ID: b.ID, Kind: kindOf(b.Name, d.declared), Name: b.Name, Input: input,
			Provider: providerName, Raw: b.raw,
		}
		if c.Kind == schema.ProviderToolCodeExecution {
			// The call may not have run yet (a paused turn, or one that
			// also calls a function): its container must still go back.
			c.Container = d.container
		}
		return schema.ProviderToolCallPart(c), true
	case isServerToolResult(b.Type):
		name := d.calls[b.ToolUseID]
		if name == "" {
			// A result whose call came in an earlier response: a turn
			// resumed after client tool results starts with it.
			name = strings.TrimSuffix(b.Type, "_tool_result")
		}
		c := schema.ProviderToolContent{
			ID: b.ToolUseID, Kind: kindOf(name, d.declared), Name: name,
			Provider: providerName, Raw: b.raw,
		}
		resultFromWire(b.raw, &c)
		if c.Kind == schema.ProviderToolCodeExecution {
			c.Container = d.container
		}
		return schema.ProviderToolResultPart(c), true
	}
	return schema.ContentPart{}, false
}

// resultFromWire reads the sources, output or error code of a server
// tool result into c.
func resultFromWire(raw json.RawMessage, c *schema.ProviderToolContent) {
	var block struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &block) != nil || len(block.Content) == 0 {
		return
	}
	// web_search_tool_result: a list of results.
	if block.Content[0] == '[' {
		var results []struct {
			Type  string `json:"type"`
			URL   string `json:"url"`
			Title string `json:"title"`
		}
		if json.Unmarshal(block.Content, &results) == nil {
			for _, r := range results {
				if r.URL != "" {
					c.Sources = append(c.Sources, schema.Source{URL: r.URL, Title: r.Title})
				}
			}
		}
		return
	}
	// Any other result, or an error: one object.
	// Its own content is a fetched document (web fetch) or a list of
	// output files (code execution), so it is read apart.
	var obj struct {
		ErrorCode string          `json:"error_code"`
		URL       string          `json:"url"`
		Content   json.RawMessage `json:"content"`
		Stdout    string          `json:"stdout"`
		Stderr    string          `json:"stderr"`
	}
	if json.Unmarshal(block.Content, &obj) != nil {
		return
	}
	switch {
	case obj.ErrorCode != "":
		c.Error = obj.ErrorCode
	case obj.URL != "":
		var doc struct {
			Title string `json:"title"`
		}
		if len(obj.Content) > 0 && obj.Content[0] == '{' {
			_ = json.Unmarshal(obj.Content, &doc)
		}
		c.Sources = []schema.Source{{URL: obj.URL, Title: doc.Title}}
	default:
		c.Output = obj.Stdout + obj.Stderr
	}
}

// groundingFromWire reads a text block's citations. Citations of a web
// page carry its URL; citations into a fetched document carry the
// document's title only. Anthropic cites a whole text block, so Start and
// End stay zero.
func groundingFromWire(raw json.RawMessage) *schema.Grounding {
	g := &schema.Grounding{Provider: providerName, Raw: raw, Citations: []schema.Citation{}}
	var cites []struct {
		URL           string `json:"url"`
		Title         string `json:"title"`
		DocumentTitle string `json:"document_title"`
		CitedText     string `json:"cited_text"`
	}
	if json.Unmarshal(raw, &cites) != nil {
		return g
	}
	for _, c := range cites {
		title := c.Title
		if title == "" {
			title = c.DocumentTitle
		}
		g.Citations = append(g.Citations, schema.Citation{URL: c.URL, Title: title, CitedText: c.CitedText})
	}
	return g
}

// providerToolToWire returns the block a provider tool part goes back as:
// its raw form, when this adapter produced it. Parts another adapter
// produced are left out (ok false): no other API's blocks are valid here.
func providerToolToWire(p schema.ContentPart) (wireContentBlock, bool) {
	c := p.ProviderTool
	if c == nil || c.Provider != providerName || len(c.Raw) == 0 {
		return wireContentBlock{}, false
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(c.Raw, &head) != nil || head.Type == "" {
		return wireContentBlock{}, false
	}
	return wireContentBlock{Type: head.Type, raw: c.Raw}, true
}

// lastContainer is the code execution sandbox the conversation last
// used, which the next request names to keep its files and state.
func lastContainer(msgs []schema.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		content := msgs[i].Content
		for j := len(content) - 1; j >= 0; j-- {
			if c := content[j].ProviderTool; c != nil && c.Provider == providerName && c.Container != "" {
				return c.Container
			}
		}
	}
	return ""
}
