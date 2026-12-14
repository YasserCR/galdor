// Package compact shortens a conversation that is outgrowing the model's
// context window.
//
// A Compactor takes the running message list and returns a shorter one
// that keeps what the model needs to carry on. Two are provided:
//
//   - Window keeps the system messages and the most recent turns.
//   - Summarize replaces the older turns with a summary written by a
//     model, once the conversation passes a token threshold.
//
// Both keep a tool call and its results together: the shortened list
// never starts with a tool result whose call was dropped. Plug one into
// agent.Config.Compact, or call it yourself before each model call.
package compact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

// Compactor shortens a conversation. It returns msgs unchanged when
// there is nothing to do. It must not modify msgs in place.
type Compactor interface {
	Compact(ctx context.Context, msgs []schema.Message) ([]schema.Message, error)
}

// Func adapts a function to Compactor.
type Func func(ctx context.Context, msgs []schema.Message) ([]schema.Message, error)

// Compact calls f.
func (f Func) Compact(ctx context.Context, msgs []schema.Message) ([]schema.Message, error) {
	return f(ctx, msgs)
}

// Estimate returns a rough token count for msgs: about four characters
// per token for text, tool arguments and reasoning, and a flat 1,000
// per image. It is meant for deciding when to compact, not for billing;
// providers count differently.
func Estimate(msgs []schema.Message) int {
	chars := 0
	images := 0
	for _, m := range msgs {
		chars += 8 // role and framing
		for _, p := range m.Content {
			switch p.Type {
			case schema.ContentTypeImage:
				images++
			default:
				chars += len(p.Text)
			}
		}
		for _, c := range m.ToolCalls {
			chars += len(c.Name) + len(c.Arguments)
		}
	}
	return chars/4 + images*1000
}

// Window keeps every system message and the last n other messages. The
// cut moves earlier when it would separate tool results from the
// assistant message that requested them. n <= 0 keeps everything.
func Window(n int) Compactor {
	return Func(func(_ context.Context, msgs []schema.Message) ([]schema.Message, error) {
		system, rest := splitSystem(msgs)
		if n <= 0 || len(rest) <= n {
			return msgs, nil
		}
		cut := safeCut(rest, len(rest)-n)
		if cut == 0 {
			return msgs, nil
		}
		out := make([]schema.Message, 0, len(system)+len(rest)-cut)
		out = append(out, system...)
		return append(out, rest[cut:]...), nil
	})
}

// SummarizeConfig configures Summarize.
type SummarizeConfig struct {
	// Provider and Model write the summary. Required. A small, fast
	// model is usually enough.
	Provider provider.Provider
	Model    string

	// Threshold is the estimated size, in tokens, past which the
	// conversation is compacted (see Estimate). Required.
	Threshold int

	// KeepRecent is how many of the latest non-system messages stay
	// word for word. The cut moves earlier to keep tool calls with
	// their results. Default 8.
	KeepRecent int

	// Instructions replace the default summarization instructions.
	Instructions string

	// MaxTokens caps the summary's length. Default 2048.
	MaxTokens int

	// KeepTools names tools whose results must survive compaction word
	// for word, such as skill.ActivateToolName: their latest result for
	// each distinct input is copied into the summary message as is.
	KeepTools []string

	// OnUsage, when set, receives the tokens each summarization call
	// used, so they can be counted with the rest of the run.
	OnUsage func(schema.Usage)
}

// SummaryPrefix opens every summary message Summarize writes.
const SummaryPrefix = "[Summary of the earlier conversation]"

const defaultInstructions = `You are compacting a conversation between a user and an AI assistant so the assistant can continue the work with less context. Write a concise summary of the conversation below. Keep:
- the user's goal and every requirement or constraint they stated;
- decisions made and the reasons given;
- facts learned from tool results that are still needed: names, identifiers, numbers, paths, URLs;
- what has been done and what remains to be done.
Drop greetings, repetition and tool output that is no longer relevant. Write in the conversation's language. Reply with the summary only.`

// Summarize returns a Compactor that, once the conversation's estimated
// size passes cfg.Threshold, asks a model to summarize everything but
// the system messages and the latest cfg.KeepRecent messages, and puts
// the summary in their place.
//
// The summary goes into a user message that opens with SummaryPrefix.
// When the kept messages already start with a user message, the summary
// is added to the front of that message instead, so roles keep
// alternating for providers that require it.
func Summarize(cfg SummarizeConfig) (Compactor, error) {
	if cfg.Provider == nil {
		return nil, errors.New("compact: SummarizeConfig.Provider is required")
	}
	if cfg.Model == "" {
		return nil, errors.New("compact: SummarizeConfig.Model is required")
	}
	if cfg.Threshold <= 0 {
		return nil, errors.New("compact: SummarizeConfig.Threshold must be positive")
	}
	if cfg.KeepRecent <= 0 {
		cfg.KeepRecent = 8
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 2048
	}
	if cfg.Instructions == "" {
		cfg.Instructions = defaultInstructions
	}
	keep := map[string]bool{}
	for _, t := range cfg.KeepTools {
		keep[t] = true
	}
	return Func(func(ctx context.Context, msgs []schema.Message) ([]schema.Message, error) {
		if Estimate(msgs) <= cfg.Threshold {
			return msgs, nil
		}
		system, rest := splitSystem(msgs)
		cut := 0
		if len(rest) > cfg.KeepRecent {
			cut = safeCut(rest, len(rest)-cfg.KeepRecent)
		}
		if cut == 0 {
			return msgs, nil
		}
		old, recent := rest[:cut], rest[cut:]

		maxTokens := cfg.MaxTokens
		resp, err := cfg.Provider.Generate(ctx, provider.Request{
			Model: cfg.Model,
			Messages: []schema.Message{
				schema.SystemMessage(cfg.Instructions),
				schema.UserMessage(transcript(old)),
			},
			MaxTokens: &maxTokens,
		})
		if err != nil {
			return nil, fmt.Errorf("compact: summarize: %w", err)
		}
		if cfg.OnUsage != nil {
			cfg.OnUsage(resp.Usage)
		}
		summary := strings.TrimSpace(resp.Message.Text())
		if summary == "" {
			return nil, errors.New("compact: summarize: the model returned an empty summary")
		}

		text := SummaryPrefix + "\n" + summary
		if kept := keptResults(old, keep); kept != "" {
			text += "\n\n" + kept
		}
		out := make([]schema.Message, 0, len(system)+len(recent)+1)
		out = append(out, system...)
		if len(recent) > 0 && recent[0].Role == schema.RoleUser && recent[0].ToolCallID == "" {
			first := recent[0]
			first.Content = append([]schema.ContentPart{schema.TextPart(text + "\n\n")}, first.Content...)
			out = append(out, first)
			return append(out, recent[1:]...), nil
		}
		out = append(out, schema.UserMessage(text))
		return append(out, recent...), nil
	}), nil
}

// splitSystem separates system messages from the rest, keeping order.
func splitSystem(msgs []schema.Message) (system, rest []schema.Message) {
	for _, m := range msgs {
		if m.Role == schema.RoleSystem {
			system = append(system, m)
		} else {
			rest = append(rest, m)
		}
	}
	return system, rest
}

// safeCut moves cut earlier until rest[cut:] does not start with a tool
// result, so no result is kept without the call that produced it.
func safeCut(rest []schema.Message, cut int) int {
	for cut > 0 && cut < len(rest) && rest[cut].Role == schema.RoleTool {
		cut--
	}
	return cut
}

// transcript renders messages as plain text for the summarizer.
func transcript(msgs []schema.Message) string {
	var b strings.Builder
	b.WriteString("Conversation to summarize:\n\n")
	for _, m := range msgs {
		switch m.Role {
		case schema.RoleTool:
			fmt.Fprintf(&b, "[tool result %s]\n%s\n\n", m.ToolCallID, m.Text())
		default:
			text := strings.TrimSpace(m.Text())
			if text != "" {
				fmt.Fprintf(&b, "[%s]\n%s\n\n", m.Role, text)
			}
			for _, c := range m.ToolCalls {
				fmt.Fprintf(&b, "[%s calls tool %s (%s)]\n%s\n\n", m.Role, c.Name, c.ID, compactJSON(c.Arguments))
			}
		}
	}
	return b.String()
}

func compactJSON(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

// keptResults copies, word for word, the latest result of each call to
// one of the keep tools, deduplicated by call arguments.
func keptResults(msgs []schema.Message, keep map[string]bool) string {
	if len(keep) == 0 {
		return ""
	}
	type call struct{ name, args string }
	calls := map[string]call{}
	for _, m := range msgs {
		for _, c := range m.ToolCalls {
			if keep[c.Name] {
				calls[c.ID] = call{c.Name, compactJSON(c.Arguments)}
			}
		}
	}
	var order []call
	latest := map[call]string{}
	for _, m := range msgs {
		c, ok := calls[m.ToolCallID]
		if m.Role != schema.RoleTool || !ok {
			continue
		}
		if _, seen := latest[c]; !seen {
			order = append(order, c)
		}
		latest[c] = m.Text()
	}
	if len(order) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Tool results kept from the earlier conversation, word for word:")
	for _, c := range order {
		fmt.Fprintf(&b, "\n\n[%s %s]\n%s", c.name, c.args, latest[c])
	}
	return b.String()
}
