package bedrock

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	brtypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	"github.com/YasserCR/galdor/pkg/provider"
	"github.com/YasserCR/galdor/pkg/schema"
)

func TestParseClaudeModel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id           string
		family       string
		major, minor int
		legacy, ok   bool
	}{
		{"global.anthropic.claude-opus-5-5", "opus", 5, 5, false, true},
		{"anthropic.claude-opus-4-6-v1", "opus", 4, 6, false, true},
		{"us.anthropic.claude-haiku-4-5-20251001-v1:0", "haiku", 4, 5, false, true},
		{"anthropic.claude-sonnet-4-20250514-v1:0", "sonnet", 4, 0, false, true},
		{"anthropic.claude-fable-5", "fable", 5, 0, false, true},
		{"arn:aws:bedrock:us-east-1:000000000000:inference-profile/global.anthropic.claude-sonnet-5-5", "sonnet", 5, 5, false, true},
		{"anthropic.claude-3-5-haiku-20241022-v1:0", "", 0, 0, true, true},
		{"amazon.nova-pro-v1:0", "", 0, 0, false, false},
		{"arn:aws:bedrock:us-east-1:000000000000:application-inference-profile/abc123", "", 0, 0, false, false},
	}
	for _, tc := range cases {
		v := parseClaudeModel(tc.id)
		if v.family != tc.family || v.major != tc.major || v.minor != tc.minor || v.legacy != tc.legacy || v.ok != tc.ok {
			t.Errorf("parseClaudeModel(%q) = %+v", tc.id, v)
		}
	}
}

func TestAdaptiveThinkingAndForcedToolChoice(t *testing.T) {
	t.Parallel()
	cases := []struct {
		id                string
		adaptive, noForce bool
	}{
		{"global.anthropic.claude-haiku-4-5-20251001-v1:0", false, false},
		{"anthropic.claude-opus-4-5-20251101-v1:0", false, false},
		{"anthropic.claude-sonnet-4-6", true, false},
		{"global.anthropic.claude-opus-4-8", true, false},
		{"global.anthropic.claude-haiku-5-5", true, false},
		{"global.anthropic.claude-sonnet-5", true, false},
		{"global.anthropic.claude-sonnet-5-5", true, true},
		{"us.anthropic.claude-opus-5-5", true, true},
		{"global.anthropic.claude-fable-5", true, false},
		{"global.anthropic.claude-fable-5-2", true, true},
		{"anthropic.claude-3-5-haiku-20241022-v1:0", false, false},
		{"amazon.nova-pro-v1:0", false, false},
	}
	for _, tc := range cases {
		if got := adaptiveThinking(tc.id); got != tc.adaptive {
			t.Errorf("adaptiveThinking(%q) = %v", tc.id, got)
		}
		if got := forcedToolChoiceUnsupported(tc.id); got != tc.noForce {
			t.Errorf("forcedToolChoiceUnsupported(%q) = %v", tc.id, got)
		}
	}
}

func additionalFields(t *testing.T, in *bedrockruntime.ConverseInput) map[string]any {
	t.Helper()
	if in.AdditionalModelRequestFields == nil {
		t.Fatal("AdditionalModelRequestFields is nil")
	}
	b, err := in.AdditionalModelRequestFields.MarshalSmithyDocument()
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestBuildConverseInput_AdaptiveThinking(t *testing.T) {
	t.Parallel()
	temp := 0.5
	maxTokens := 2048
	in, err := buildConverseInput(provider.Request{
		Model:       "global.anthropic.claude-sonnet-5-5",
		Temperature: &temp,
		MaxTokens:   &maxTokens,
		Messages:    []schema.Message{schema.UserMessage("hi")},
		Reasoning:   &provider.ReasoningConfig{Enabled: true, Budget: 8192, Effort: provider.ReasoningEffortHigh},
	})
	if err != nil {
		t.Fatal(err)
	}
	fields := additionalFields(t, in)
	if _, ok := fields["reasoning_config"]; ok {
		t.Error("reasoning_config must not be sent to an adaptive model")
	}
	th, _ := fields["thinking"].(map[string]any)
	if th["type"] != "adaptive" || th["display"] != "summarized" {
		t.Errorf("thinking = %v", fields["thinking"])
	}
	if _, ok := th["budget_tokens"]; ok {
		t.Error("budget_tokens must not be sent to an adaptive model")
	}
	oc, _ := fields["output_config"].(map[string]any)
	if oc["effort"] != "high" {
		t.Errorf("output_config = %v", fields["output_config"])
	}
	if in.InferenceConfig.Temperature != nil {
		t.Error("temperature must be dropped when reasoning is on")
	}
	if got := aws.ToInt32(in.InferenceConfig.MaxTokens); got != 2048 {
		t.Errorf("max_tokens = %d, want the caller's 2048", got)
	}

	// Without an effort, no output_config.
	in, err = buildConverseInput(provider.Request{
		Model:     "global.anthropic.claude-opus-4-7",
		Reasoning: &provider.ReasoningConfig{Enabled: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := additionalFields(t, in)["output_config"]; ok {
		t.Error("output_config must be omitted without an effort")
	}
}

func TestBuildConverseInput_BudgetThinkingOnOlderClaude(t *testing.T) {
	t.Parallel()
	in, err := buildConverseInput(provider.Request{
		Model:     "global.anthropic.claude-haiku-4-5-20251001-v1:0",
		Reasoning: &provider.ReasoningConfig{Enabled: true, Budget: 2048, Effort: provider.ReasoningEffortHigh},
	})
	if err != nil {
		t.Fatal(err)
	}
	rc, _ := additionalFields(t, in)["reasoning_config"].(map[string]any)
	if rc["type"] != "enabled" || rc["budget_tokens"] != float64(2048) {
		t.Errorf("reasoning_config = %v", rc)
	}
}

func TestBuildConverseInput_ForcedToolChoiceFallsBackToAuto(t *testing.T) {
	t.Parallel()
	for model, wantAny := range map[string]bool{
		"global.anthropic.claude-opus-5-5":                true,
		"global.anthropic.claude-haiku-5-5":               false,
		"global.anthropic.claude-haiku-4-5-20251001-v1:0": false,
	} {
		in, err := buildConverseInput(provider.Request{
			Model:      model,
			Messages:   []schema.Message{schema.UserMessage("hi")},
			Tools:      []schema.ToolDef{{Name: "t", Schema: json.RawMessage(`{"type":"object"}`)}},
			ToolChoice: provider.ToolChoiceRequired,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, isAuto := in.ToolConfig.ToolChoice.(*brtypes.ToolChoiceMemberAuto)
		_, isAny := in.ToolConfig.ToolChoice.(*brtypes.ToolChoiceMemberAny)
		if wantAny && !isAuto {
			t.Errorf("%s: ToolChoice = %T, want auto", model, in.ToolConfig.ToolChoice)
		}
		if !wantAny && !isAny {
			t.Errorf("%s: ToolChoice = %T, want any", model, in.ToolConfig.ToolChoice)
		}
	}
}

func TestResponseFromConverse_KeepsSignedEmptyAndRedactedReasoning(t *testing.T) {
	t.Parallel()
	out := &bedrockruntime.ConverseOutput{
		Output: &brtypes.ConverseOutputMemberMessage{
			Value: brtypes.Message{
				Role: brtypes.ConversationRoleAssistant,
				Content: []brtypes.ContentBlock{
					&brtypes.ContentBlockMemberReasoningContent{
						Value: &brtypes.ReasoningContentBlockMemberReasoningText{
							Value: brtypes.ReasoningTextBlock{Text: aws.String(""), Signature: aws.String("sig-1")},
						},
					},
					&brtypes.ContentBlockMemberReasoningContent{
						Value: &brtypes.ReasoningContentBlockMemberRedactedContent{Value: []byte{1, 2, 3}},
					},
					&brtypes.ContentBlockMemberText{Value: "answer"},
				},
			},
		},
		StopReason: brtypes.StopReasonEndTurn,
	}
	resp, err := responseFromConverse(out, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := resp.Message.Content
	if len(c) != 3 {
		t.Fatalf("content = %+v", c)
	}
	if c[0].Type != schema.ContentTypeThinking || c[0].Text != "" || c[0].Signature != "sig-1" {
		t.Errorf("signed empty block = %+v", c[0])
	}
	if c[1].Type != schema.ContentTypeRedactedThinking || c[1].Signature != base64.StdEncoding.EncodeToString([]byte{1, 2, 3}) {
		t.Errorf("redacted block = %+v", c[1])
	}

	// Both go back on the next turn.
	blocks, err := partsToBlocks(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != 3 {
		t.Fatalf("blocks = %d, want 3", len(blocks))
	}
	rc, ok := blocks[1].(*brtypes.ContentBlockMemberReasoningContent)
	if !ok {
		t.Fatalf("block 1 = %T", blocks[1])
	}
	red, ok := rc.Value.(*brtypes.ReasoningContentBlockMemberRedactedContent)
	if !ok || string(red.Value) != string([]byte{1, 2, 3}) {
		t.Errorf("redacted block sent as %+v", rc.Value)
	}
}

func TestStream_KeepsEachReasoningBlock(t *testing.T) {
	t.Parallel()
	reasoning := func(idx int32, d brtypes.ReasoningContentBlockDelta) brtypes.ConverseStreamOutput {
		return &brtypes.ConverseStreamOutputMemberContentBlockDelta{
			Value: brtypes.ContentBlockDeltaEvent{
				ContentBlockIndex: aws.Int32(idx),
				Delta:             &brtypes.ContentBlockDeltaMemberReasoningContent{Value: d},
			},
		}
	}
	ch := make(chan brtypes.ConverseStreamOutput, 16)
	ch <- &brtypes.ConverseStreamOutputMemberMessageStart{
		Value: brtypes.MessageStartEvent{Role: brtypes.ConversationRoleAssistant},
	}
	ch <- reasoning(0, &brtypes.ReasoningContentBlockDeltaMemberText{Value: "first"})
	ch <- reasoning(0, &brtypes.ReasoningContentBlockDeltaMemberSignature{Value: "sig-a"})
	ch <- reasoning(1, &brtypes.ReasoningContentBlockDeltaMemberSignature{Value: "sig-b"})
	ch <- reasoning(2, &brtypes.ReasoningContentBlockDeltaMemberRedactedContent{Value: []byte{9}})
	ch <- &brtypes.ConverseStreamOutputMemberContentBlockDelta{
		Value: brtypes.ContentBlockDeltaEvent{
			ContentBlockIndex: aws.Int32(3),
			Delta:             &brtypes.ContentBlockDeltaMemberText{Value: "answer"},
		},
	}
	ch <- &brtypes.ConverseStreamOutputMemberMessageStop{
		Value: brtypes.MessageStopEvent{StopReason: brtypes.StopReasonEndTurn},
	}
	close(ch)

	r := newTestStreamReader(ch)
	defer r.Close()
	var stop *schema.Message
	for _, ev := range drain(t, r) {
		if ev.Type == provider.EventMessageStop {
			stop = ev.Message
		}
	}
	if stop == nil || len(stop.Content) != 3 {
		t.Fatalf("stop message = %+v", stop)
	}
	c := stop.Content
	if c[0].Text != "first" || c[0].Signature != "sig-a" {
		t.Errorf("block 0 = %+v", c[0])
	}
	if c[1].Type != schema.ContentTypeThinking || c[1].Text != "" || c[1].Signature != "sig-b" {
		t.Errorf("block 1 = %+v", c[1])
	}
	if c[2].Type != schema.ContentTypeRedactedThinking || c[2].Signature != base64.StdEncoding.EncodeToString([]byte{9}) {
		t.Errorf("block 2 = %+v", c[2])
	}
}
