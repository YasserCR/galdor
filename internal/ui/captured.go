package ui

import (
	"encoding/json"

	"github.com/YasserCR/galdor/pkg/observability"
	"github.com/YasserCR/galdor/pkg/schema"
)

// capturedContent is the content a provider span recorded under
// observability.WithCaptureContent. A payload that fails to decode is
// kept verbatim in the matching raw field so the page can still show it.
type capturedContent struct {
	prompt        []schema.Message
	completion    *schema.Message
	promptRaw     string
	completionRaw string
}

func (c capturedContent) any() bool {
	return c.prompt != nil || c.completion != nil || c.promptRaw != "" || c.completionRaw != ""
}

// Attributes written by galdor before it followed the GenAI semantic
// conventions, read so older runs still render.
const (
	legacyAttrPrompt        = "gen_ai.prompt"
	legacyAttrCompletion    = "gen_ai.completion"
	legacyAttrReasoning     = "gen_ai.reasoning"
	legacyAttrProvider      = "galdor.provider.name"
	legacyAttrToolInputSize = "gen_ai.tool.input_size_bytes"
	legacyAttrToolOutSize   = "gen_ai.tool.output_size_bytes"
)

// contentKeys are the attributes the content panels render, kept out of
// the plain attribute table.
var contentKeys = map[string]bool{
	observability.AttrGenAIInputMessages:   true,
	observability.AttrGenAIOutputMessages:  true,
	observability.AttrGenAIToolDefinitions: true,
	legacyAttrPrompt:                       true,
	legacyAttrCompletion:                   true,
	legacyAttrReasoning:                    true,
}

// readCaptured reads a span's captured content: the GenAI semantic
// conventions' attributes, or the galdor attributes runs recorded by
// earlier versions carry.
func readCaptured(attrs map[string]any) capturedContent {
	var c capturedContent
	if raw := stringAttr(attrs, observability.AttrGenAIInputMessages); raw != "" {
		if msgs, err := observability.DecodeInputMessages(raw); err == nil {
			c.prompt = msgs
		} else {
			c.promptRaw = raw
		}
	} else if raw := stringAttr(attrs, legacyAttrPrompt); raw != "" {
		var msgs []schema.Message
		if err := json.Unmarshal([]byte(raw), &msgs); err == nil {
			c.prompt = msgs
		} else {
			c.promptRaw = raw
		}
	}

	if raw := stringAttr(attrs, observability.AttrGenAIOutputMessages); raw != "" {
		if msgs, err := observability.DecodeOutputMessages(raw); err == nil && len(msgs) > 0 {
			c.completion = &msgs[0]
		} else {
			c.completionRaw = raw
		}
	} else if raw := stringAttr(attrs, legacyAttrCompletion); raw != "" {
		var m schema.Message
		if err := json.Unmarshal([]byte(raw), &m); err == nil {
			c.completion = &m
		} else {
			c.completionRaw = raw
		}
	}

	// Older runs kept reasoning in an attribute of its own.
	if raw := stringAttr(attrs, legacyAttrReasoning); raw != "" {
		var parts []string
		if err := json.Unmarshal([]byte(raw), &parts); err == nil && len(parts) > 0 {
			if c.completion == nil {
				c.completion = &schema.Message{Role: schema.RoleAssistant}
			}
			for _, p := range parts {
				c.completion.Content = append(c.completion.Content, schema.ThinkingPart(p))
			}
		}
	}
	return c
}
