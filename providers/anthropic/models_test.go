package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func tool(name string) schema.ToolDef {
	return schema.ToolDef{Name: name, Schema: json.RawMessage(`{"type":"object","properties":{}}`)}
}

func TestParseModel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id   string
		want modelVersion
	}{
		{"claude-opus-5-5", modelVersion{family: "opus", major: 5, minor: 5, ok: true}},
		{"claude-haiku-4-5-20251001", modelVersion{family: "haiku", major: 4, minor: 5, ok: true}},
		{"claude-sonnet-4-20250514", modelVersion{family: "sonnet", major: 4, ok: true}},
		{"claude-sonnet-5", modelVersion{family: "sonnet", major: 5, ok: true}},
		{"claude-3-5-haiku-20241022", modelVersion{legacy: true, ok: true}},
		{"anthropic/claude-fable-5-2", modelVersion{family: "fable", major: 5, minor: 2, ok: true}},
		{"claude-mythos-preview", modelVersion{}},
		{"gpt-4o", modelVersion{}},
		{"m", modelVersion{}},
	}
	for _, c := range cases {
		if got := parseModel(c.id); got != c.want {
			t.Errorf("parseModel(%q) = %+v, want %+v", c.id, got, c.want)
		}
	}
}

func TestBudgetThinkingOnly(t *testing.T) {
	t.Parallel()
	budget := []string{"claude-haiku-4-5", "claude-opus-4-5-20251101", "claude-sonnet-4-20250514", "claude-3-7-sonnet-20250219"}
	adaptive := []string{"claude-sonnet-4-6", "claude-opus-4-7", "claude-sonnet-5", "claude-haiku-5-5", "claude-opus-5-5", "claude-fable-5-2", "some-future-model"}
	for _, m := range budget {
		if !budgetThinkingOnly(m) {
			t.Errorf("budgetThinkingOnly(%q) = false, want true", m)
		}
	}
	for _, m := range adaptive {
		if budgetThinkingOnly(m) {
			t.Errorf("budgetThinkingOnly(%q) = true, want false", m)
		}
	}
}

func TestForcedToolChoiceUnsupported(t *testing.T) {
	t.Parallel()
	rejects := []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-fable-5-1", "claude-fable-5-2", "claude-mythos-5-2", "claude-opus-6"}
	accepts := []string{"claude-haiku-5-5", "claude-opus-5", "claude-sonnet-5", "claude-fable-5", "claude-opus-4-8", "claude-haiku-4-5", "claude-3-5-haiku-20241022", "m"}
	for _, m := range rejects {
		if !forcedToolChoiceUnsupported(m) {
			t.Errorf("forcedToolChoiceUnsupported(%q) = false, want true", m)
		}
	}
	for _, m := range accepts {
		if forcedToolChoiceUnsupported(m) {
			t.Errorf("forcedToolChoiceUnsupported(%q) = true, want false", m)
		}
	}
}

func TestBuildRequest_AdaptiveThinking(t *testing.T) {
	t.Parallel()
	temp := 0.5
	got, err := buildRequest(provider.Request{
		Model:       "claude-sonnet-5-5",
		Temperature: &temp,
		Reasoning:   &provider.ReasoningConfig{Enabled: true, Budget: 8000, Effort: provider.ReasoningEffortLow},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Thinking == nil || got.Thinking.Type != "adaptive" || got.Thinking.Display != "summarized" || got.Thinking.BudgetTokens != 0 {
		t.Errorf("Thinking = %+v, want adaptive/summarized with no budget", got.Thinking)
	}
	if got.OutputConfig == nil || got.OutputConfig.Effort != "low" {
		t.Errorf("OutputConfig = %+v, want effort low", got.OutputConfig)
	}
	if got.Temperature != nil {
		t.Error("temperature must be dropped when thinking is on")
	}
	raw, _ := json.Marshal(got)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if th, _ := m["thinking"].(map[string]any); th["budget_tokens"] != nil {
		t.Errorf("budget_tokens must not be sent with adaptive thinking: %s", raw)
	}

	// No effort: output_config stays out of the request.
	got, _ = buildRequest(provider.Request{
		Model:     "claude-opus-5-5",
		Reasoning: &provider.ReasoningConfig{Enabled: true},
	}, false)
	if got.OutputConfig != nil {
		t.Errorf("OutputConfig = %+v, want nil without effort", got.OutputConfig)
	}
}

func TestBuildRequest_ForcedToolChoiceFallsBackToAuto(t *testing.T) {
	t.Parallel()
	for model, want := range map[string]string{"claude-opus-5-5": "auto", "claude-haiku-5-5": "any"} {
		got, err := buildRequest(provider.Request{
			Model:      model,
			Tools:      []schema.ToolDef{tool("get_weather")},
			ToolChoice: provider.ToolChoiceRequired,
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		if got.ToolChoice == nil || got.ToolChoice.Type != want {
			t.Errorf("%s: ToolChoice = %+v, want %q", model, got.ToolChoice, want)
		}
	}
}

func TestBuildRequest_NativeStructuredOutput(t *testing.T) {
	t.Parallel()
	schemaJSON := []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`)
	rf := &provider.ResponseFormat{Type: provider.ResponseFormatJSONSchema, Name: "person", Schema: schemaJSON}

	got, err := buildRequest(provider.Request{
		Model:          "claude-sonnet-5-5",
		Tools:          []schema.ToolDef{tool("lookup")},
		ResponseFormat: rf,
		Reasoning:      &provider.ReasoningConfig{Enabled: true, Effort: provider.ReasoningEffortHigh},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.OutputConfig == nil || got.OutputConfig.Format == nil || got.OutputConfig.Format.Type != "json_schema" {
		t.Fatalf("OutputConfig = %+v, want a json_schema format", got.OutputConfig)
	}
	if string(got.OutputConfig.Format.Schema) != string(schemaJSON) || got.OutputConfig.Effort != "high" {
		t.Errorf("OutputConfig = %+v, want the schema and effort high", got.OutputConfig)
	}
	if len(got.Tools) != 1 || got.Tools[0].Name != "lookup" || got.ToolChoice != nil {
		t.Errorf("caller tools must stay and no tool_choice be forced: tools=%+v choice=%+v", got.Tools, got.ToolChoice)
	}

	// Models that accept a forced tool keep the synthetic-tool path.
	got, _ = buildRequest(provider.Request{Model: "claude-haiku-4-5", ResponseFormat: rf}, false)
	if got.OutputConfig != nil || got.ToolChoice == nil || got.ToolChoice.Type != "tool" {
		t.Errorf("haiku-4-5: OutputConfig=%+v ToolChoice=%+v, want forced tool", got.OutputConfig, got.ToolChoice)
	}
}
